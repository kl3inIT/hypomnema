package subscription

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Google can report a relative reset on refusals. Allow a few minutes of drift in the same quota cycle.
const groupResetJitter = 5 * time.Minute

type groupRestKey struct {
	account string
	group   agyquota.Group
}

// WithGroupWaitClearer connects the gateway's in-memory rests before the service starts serving.
func (s *Service) WithGroupWaitClearer(clearWait func(string, agyquota.Group)) {
	s.clearGroupWait = clearWait
}

// CoolAntigravityGroup records a quota refusal from direct gateway inference alongside worker refusals.
func (s *Service) CoolAntigravityGroup(ctx context.Context, id string, group agyquota.Group, until time.Time,
	reason string, remember func(),
) error {
	s.groupCooldownMu.Lock()
	defer s.groupCooldownMu.Unlock()

	if err := s.accounts.CoolAntigravityGroup(ctx, id, group, until, reason); err != nil {
		return err
	}
	remember()
	return nil
}

func usageGroupRests(a Account) []orchestration.GroupCooldown {
	var rests []orchestration.GroupCooldown
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		if rest, ok := a.GroupCooling[group]; ok && rest.Code == usageLimitCode {
			rests = append(rests, orchestration.GroupCooldown{
				Runtime: a.Runtime, AccountRef: a.ID, QuotaGroup: group, GroupRest: rest,
			})
		}
	}

	return rests
}

func limitGroupName(group agyquota.Group) string {
	if group == agyquota.Gemini {
		return groupGemini
	}
	return groupClaudeGPT
}

// quotaBackForGroup applies the same evidence as an account-wide release to just this group's windows.
func quotaBackForGroup(limits Limits, err error, group agyquota.Group) error {
	label := limitGroupName(group)
	scoped := Limits{Stale: limits.Stale, Windows: groupWindows(limits, label)}
	if why := quotaBack(scoped, err); why != nil {
		return fmt.Errorf("%s: %w", label, why)
	}

	return nil
}

func groupWindows(limits Limits, label string) []Window {
	suffix := groupWindow("", label)
	var windows []Window
	for _, w := range limits.Windows {
		if strings.HasSuffix(w.Name, suffix) {
			windows = append(windows, w)
		}
	}
	return windows
}

func (s *Service) servesGroup(a Account, group agyquota.Group) func(string) bool {
	serves := s.servesUpstream(a)
	return func(model string) bool { return agyquota.ForModel(model) == group && serves(model) }
}

func (s *Service) afterAntigravityReading(ctx context.Context, a, before Account, limits Limits) {
	if a.Status != orchestration.AccountActive || a.OffCode != "" || limits.Stale != nil {
		return
	}

	s.groupCooldownMu.Lock()
	defer s.groupCooldownMu.Unlock()

	if s.latestLimits(a.ID).ReadAt.After(limits.ReadAt) {
		return
	}
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		if quotaBackForGroup(limits, nil, group) != nil {
			for _, w := range groupWindows(limits, limitGroupName(group)) {
				if w.UsedPercent >= 100 {
					delete(s.groupCleared, groupRestKey{a.ID, group})
					break
				}
			}
			continue
		}

		rest, resting := before.GroupCooling[group]
		if !resting {
			s.usableModelsAfter(ctx, a, limits.ReadAt, "reading", s.servesGroup(a, group))
			continue
		}
		if rest.Code != usageLimitCode || !rest.Until.After(s.clock.Now()) {
			continue
		}

		seen := orchestration.GroupCooldown{Runtime: a.Runtime, AccountRef: a.ID, QuotaGroup: group, GroupRest: rest}
		err := s.releaseGroupRest(ctx, a, seen, "reading")
		if err != nil && !errors.Is(err, orchestration.ErrCooldownChanged) {
			s.logger.WarnContext(ctx, "a group's quota rest could not be ended",
				slog.String("event", "subscription.cooldown_kept"), slog.String("account_id", a.ID),
				slog.String("quota_group", string(group)), slog.String("error", err.Error()))
		}
	}
}

func (s *Service) endGroupRest(ctx context.Context, a Account, seen orchestration.GroupCooldown, by string) error {
	s.groupCooldownMu.Lock()
	defer s.groupCooldownMu.Unlock()

	return s.releaseGroupRest(ctx, a, seen, by)
}

// releaseGroupRest runs under groupCooldownMu, so a second reading sees the watermark before trying a release.
func (s *Service) releaseGroupRest(ctx context.Context, a Account, seen orchestration.GroupCooldown, by string) error {
	key := groupRestKey{a.ID, seen.QuotaGroup}
	now := s.clock.Now()
	until := s.groupCleared[key].Add(groupResetJitter)
	if by == "reading" && now.Before(until) && !seen.Until.After(until) {
		return nil
	}

	ended, err := s.accounts.EndGroupUsageCooldown(ctx, seen, s.servesGroup(a, seen.QuotaGroup))
	if err != nil {
		return err
	}

	for key, reset := range s.groupCleared {
		if !now.Before(reset.Add(groupResetJitter)) {
			delete(s.groupCleared, key)
		}
	}
	// A manual retry can clear a shorter relock. Keep the furthest reset already observed.
	if seen.Until.After(s.groupCleared[key]) {
		s.groupCleared[key] = seen.Until
	}

	if s.clearGroupWait != nil {
		s.clearGroupWait(a.ID, seen.QuotaGroup)
	}
	s.logEnded(ctx, a, by, ended, seen.QuotaGroup)

	return nil
}
