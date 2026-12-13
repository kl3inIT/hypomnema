package orchestration

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Automatic VPA Initial resource sizing (issue #2287):
//
// From Kubernetes Vertical Pod Autoscaler (VPA) UpdateModeInitial:
//   - Newly placed workers receive a learned CPU and memory request without evicting running workers
//     (pkg/apis/autoscaling.k8s.io/v1/types.go: UpdateModeInitial).
//   - The request is the exponentially decayed VPARequestPercentile over the last 8 days (24h half-life) with a +15%
//     safety margin (pkg/recommender/config/config.go:127-137, pkg/recommender/model/aggregations_config.go:67-77,
//     pkg/recommender/util/decaying_histogram.go:37,119, pkg/recommender/logic/estimator.go:114-125,157-163), and the
//     memory ceiling the VPACeilingPercentile with the same margin (issue #2700; VPA's upperBound,
//     logic/recommender.go:134-148). VPA scales its bounds by a confidence in the history's length
//     (estimator.go:186-204), counted in per-minute samples; a Dispatch is one sample, so it is left out.
//   - An OOM-killed worker adds a bumped memory sample of max(used*1.2, used+100 MiB) where
//     used = max(requested, peak) (pkg/recommender/model/aggregations_config.go:79-81,
//     pkg/recommender/model/container.go:206-231).
//   - On 0 samples, a percentile is 0 (pkg/recommender/util/histogram.go:160-163) and the recommendation
//     floors at PodMinCPUMillicores (25m) and PodMinMemoryMb (250 MiB)
//     (pkg/recommender/config/config.go:128-129, pkg/recommender/logic/recommender.go:86-98,
//     pkg/recommender/logic/estimator.go:207-223). As soon as >= 1 sample exists, the percentiles * 1.15 apply.
//   - Recommendations are clamped to [minAllowed, maxAllowed] (pkg/recommender/routines/capping_post_processor.go:42-49).
//
// Lookup hierarchy per resource (CPU and memory independently):
//   1. (profile, repo) when repo != "" and at least 1 sample exists for (profile, repo);
//   2. profile when at least 1 sample exists for profile;
//   3. VPA cold-start floor (VPAMinCPUMillis / VPAMinMemoryBytes).

type vpaKey struct{ profile, repo string }

type weightedSample struct {
	value  float64
	weight float64
}

type vpaSeries struct {
	cpu []weightedSample // millicores
	mem []weightedSample // bytes
}

type vpaRecommender struct {
	byProfileRepo map[vpaKey]*vpaSeries
	byProfile     map[string]*vpaSeries
}

func newVPARecommender(now int64, rows []store.ListRecentDispatchResourceSamplesRow) *vpaRecommender {
	r := &vpaRecommender{
		byProfileRepo: make(map[vpaKey]*vpaSeries),
		byProfile:     make(map[string]*vpaSeries),
	}

	since := now - VPAHistoryWindow.Milliseconds()
	for _, row := range rows {
		if !row.SettledAt.Valid || row.SettledAt.Int64 < since {
			continue
		}

		weight := vpaDecayWeight(now, row.SettledAt.Int64)
		repo := normalizeVPARepo(row.RepoHost, row.Repo)

		if cpuMillis, ok := dispatchAvgCPUMillis(row); ok {
			r.addCPU(row.Profile, repo, weightedSample{value: cpuMillis, weight: weight})
		}

		if memBytes, ok := dispatchMemorySample(row); ok {
			r.addMemory(row.Profile, repo, weightedSample{value: memBytes, weight: weight})
		}
	}

	return r
}

func (r *vpaRecommender) series(profile, repo string) (profSeries, pairSeries *vpaSeries) {
	profSeries = r.byProfile[profile]
	if profSeries == nil {
		profSeries = &vpaSeries{}
		r.byProfile[profile] = profSeries
	}

	if repo != "" {
		k := vpaKey{profile: profile, repo: repo}
		pairSeries = r.byProfileRepo[k]
		if pairSeries == nil {
			pairSeries = &vpaSeries{}
			r.byProfileRepo[k] = pairSeries
		}
	}

	return profSeries, pairSeries
}

func (r *vpaRecommender) addCPU(profile, repo string, s weightedSample) {
	prof, pair := r.series(profile, repo)
	prof.cpu = append(prof.cpu, s)
	if pair != nil {
		pair.cpu = append(pair.cpu, s)
	}
}

func (r *vpaRecommender) addMemory(profile, repo string, s weightedSample) {
	prof, pair := r.series(profile, repo)
	prof.mem = append(prof.mem, s)
	if pair != nil {
		pair.mem = append(pair.mem, s)
	}
}

// recommend returns the VPA Initial request for (profile, host, repo), clamped to [minAllowed, maxAllowed]
// (and to memoryLimit when > 0).
func (r *vpaRecommender) recommend(profile, host, repo string, memoryLimit int64) request {
	repoKey := normalizeVPARepo(host, repo)
	cpuP := r.cpuPercentile(profile, repoKey, VPARequestPercentile)
	memP := r.memoryPercentile(profile, repoKey, VPARequestPercentile)

	cpuMillis := clampInt64(
		int64(math.Ceil(cpuP*(1+VPASafetyMarginFraction))),
		VPAMinCPUMillis,
		VPAMaxCPUMillis,
	)

	maxMem := int64(VPAMaxMemoryBytes)
	if memoryLimit > 0 && memoryLimit < maxMem {
		maxMem = memoryLimit
	}
	minMem := min(int64(VPAMinMemoryBytes), maxMem)

	memBytes := clampInt64(
		int64(math.Ceil(memP*(1+VPASafetyMarginFraction))),
		minMem,
		maxMem,
	)

	return request{cpuMillis: cpuMillis, memoryBytes: memBytes}
}

// ceiling is the learned memory ceiling of a worker of (profile, host, repo) in bytes, its series' high mark with
// VPA's margin (issue #2700); 0 with no history, for the node's default.
func (r *vpaRecommender) ceiling(profile, host, repo string) int64 {
	return int64(math.Ceil(r.memoryPercentile(profile, normalizeVPARepo(host, repo), VPACeilingPercentile) *
		(1 + VPASafetyMarginFraction)))
}

func (r *vpaRecommender) cpuPercentile(profile, repo string, p float64) float64 {
	if r == nil {
		return 0
	}
	if repo != "" {
		if s := r.byProfileRepo[vpaKey{profile: profile, repo: repo}]; s != nil && len(s.cpu) > 0 {
			return weightedPercentile(s.cpu, p)
		}
	}
	if s := r.byProfile[profile]; s != nil && len(s.cpu) > 0 {
		return weightedPercentile(s.cpu, p)
	}
	return 0
}

func (r *vpaRecommender) memoryPercentile(profile, repo string, p float64) float64 {
	if r == nil {
		return 0
	}
	if repo != "" {
		if s := r.byProfileRepo[vpaKey{profile: profile, repo: repo}]; s != nil && len(s.mem) > 0 {
			return weightedPercentile(s.mem, p)
		}
	}
	if s := r.byProfile[profile]; s != nil && len(s.mem) > 0 {
		return weightedPercentile(s.mem, p)
	}
	return 0
}

// vpaDecayWeight is 2^(-(now - settledAt) / VPADecayHalfLife), matching VPA's decayingHistogram.decayFactor
// with referenceTimestamp at now (pkg/recommender/util/decaying_histogram.go:37,119).
func vpaDecayWeight(now, settledAt int64) float64 {
	ageMs := max(now-settledAt, 0)
	return math.Exp2(-float64(ageMs) / float64(VPADecayHalfLife.Milliseconds()))
}

// dispatchAvgCPUMillis is a Dispatch's average CPU usage in millicores over its active running time
// (excluding time waited on questions): (cpu_usec / 1e6) / (active_ms / 1e3) * 1000 = cpu_usec / active_ms.
func dispatchAvgCPUMillis(row store.ListRecentDispatchResourceSamplesRow) (float64, bool) {
	if !row.CpuUsec.Valid || row.CpuUsec.Int64 <= 0 || !row.StartedAt.Valid || !row.SettledAt.Valid {
		return 0, false
	}
	activeMs := row.SettledAt.Int64 - row.StartedAt.Int64 - row.WaitedMs
	if activeMs <= 0 {
		return 0, false
	}
	return float64(row.CpuUsec.Int64) / float64(activeMs), true
}

// dispatchMemorySample is the memory sample a finished Dispatch contributes to VPA:
// its recorded peak, or when OOM-killed, max(used*1.2, used+100 MiB) where used = max(requested, peak)
// (pkg/recommender/model/container.go:218-220).
func dispatchMemorySample(row store.ListRecentDispatchResourceSamplesRow) (float64, bool) {
	var peak int64
	if row.MemoryPeakBytes.Valid && row.MemoryPeakBytes.Int64 > 0 {
		peak = row.MemoryPeakBytes.Int64
	}
	if row.OomKilled == 1 {
		used := max(row.MemoryBytes, peak)
		if used <= 0 {
			return 0, false
		}
		return vpaOOMBumpBytes(used), true
	}
	if peak <= 0 {
		return 0, false
	}
	return float64(peak), true
}

// vpaOOMBumpBytes computes VPA's OOM memory bump: max(used + 100 MiB, used * 1.2)
// (pkg/recommender/model/aggregations_config.go:79-81, pkg/recommender/model/container.go:219-220).
func vpaOOMBumpBytes(used int64) float64 {
	return max(float64(used)+float64(VPAOOMMinBumpUpBytes), float64(used)*VPAOOMBumpUpRatio)
}

// weightedPercentile returns the smallest sample value whose cumulative weight reaches p * totalWeight
// (matching VPA's histogram.Percentile, pkg/recommender/util/histogram.go:160-179).
func weightedPercentile(samples []weightedSample, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}

	sorted := make([]weightedSample, len(samples))
	copy(sorted, samples)
	slices.SortFunc(sorted, func(a, b weightedSample) int {
		return cmp.Compare(a.value, b.value)
	})

	var total float64
	for _, s := range sorted {
		total += s.weight
	}
	if total <= 0 {
		return 0
	}

	threshold := p * total
	var acc float64
	for _, s := range sorted {
		acc += s.weight
		if acc >= threshold {
			return s.value
		}
	}

	return sorted[len(sorted)-1].value
}

func clampInt64(v, lo, hi int64) int64 {
	return min(max(v, lo), hi)
}

func normalizeVPARepo(host, repo string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" {
		return ""
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host != "" {
		return host + "/" + repo
	}
	return repo
}
