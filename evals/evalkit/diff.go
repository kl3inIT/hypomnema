// Copyright 2022 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Adapted from Go's src/internal/diff/diff.go (go1.27.4, lines 1-261): Russ Cox's
// O(n log n) anchored diff using Szymanski's Algorithm A, tailored to unified's
// signature (hunks without file headers, no "\ No newline" markers, add/del
// counts, and merging 2*C common lines into one hunk to match git diff).

package evalkit

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

type diffPair struct{ x, y int }

// unified is the hunks of a diff from was to now with three lines of context,
// and the lines added and deleted.
func unified(was, now string, inFrom, inTo bool) (string, int, int) {
	split := func(s string, in bool) []string {
		if !in || s == "" {
			return nil
		}

		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}

	x, y := split(was, inFrom), split(now, inTo)
	if slices.Equal(x, y) {
		return "", 0, 0
	}

	const context = 3

	var (
		out        strings.Builder
		done       diffPair
		chunk      diffPair
		count      diffPair
		ctext      []string
		adds, dels int
	)

	for _, m := range tgs(x, y) {
		if m.x < done.x {
			continue
		}

		start := m
		for start.x > done.x && start.y > done.y && x[start.x-1] == y[start.y-1] {
			start.x--
			start.y--
		}

		end := m
		for end.x < len(x) && end.y < len(y) && x[end.x] == y[end.y] {
			end.x++
			end.y++
		}

		for _, s := range x[done.x:start.x] {
			ctext = append(ctext, "-"+s+"\n")
			count.x++
			dels++
		}

		for _, s := range y[done.y:start.y] {
			ctext = append(ctext, "+"+s+"\n")
			count.y++
			adds++
		}

		// Merge common runs up to 2*context (<= rather than Go's <) so adjacent
		// hunks with 6 common lines collapse into one hunk, matching git diff.
		if (end.x < len(x) || end.y < len(y)) &&
			(end.x-start.x < context || (len(ctext) > 0 && end.x-start.x <= 2*context)) {
			for _, s := range x[start.x:end.x] {
				ctext = append(ctext, " "+s+"\n")
				count.x++
				count.y++
			}

			done = end

			continue
		}

		if len(ctext) > 0 {
			n := min(end.x-start.x, context)
			for _, s := range x[start.x : start.x+n] {
				ctext = append(ctext, " "+s+"\n")
				count.x++
				count.y++
			}

			if count.x > 0 {
				chunk.x++
			}

			if count.y > 0 {
				chunk.y++
			}

			fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", chunk.x, count.x, chunk.y, count.y)

			for _, s := range ctext {
				out.WriteString(s)
			}

			count = diffPair{}
			ctext = ctext[:0]
		}

		if end.x >= len(x) && end.y >= len(y) {
			break
		}

		chunk = diffPair{end.x - context, end.y - context}
		for _, s := range x[chunk.x:end.x] {
			ctext = append(ctext, " "+s+"\n")
			count.x++
			count.y++
		}

		done = end
	}

	return out.String(), adds, dels
}

// tgs returns the pairs of indexes of the longest common subsequence of unique
// lines in x and y, bracketed by {0, 0} and {len(x), len(y)} sentinels.
// Ported from Go's src/internal/diff/diff.go:189-261 (go1.27.4).
func tgs(x, y []string) []diffPair {
	m := make(map[string]int, len(x))
	for _, s := range x {
		if c := m[s]; c > -2 {
			m[s] = c - 1
		}
	}

	for _, s := range y {
		if c := m[s]; c > -8 {
			m[s] = c - 4
		}
	}

	var xi, yi, inv []int

	for i, s := range y {
		if m[s] == -1+-4 {
			m[s] = len(yi)
			yi = append(yi, i)
		}
	}

	for i, s := range x {
		if j, ok := m[s]; ok && j >= 0 {
			xi = append(xi, i)
			inv = append(inv, j)
		}
	}

	J := inv
	n := len(xi)
	T := make([]int, n)
	L := make([]int, n)

	for i := range T {
		T[i] = n + 1
	}

	for i := range n {
		k := sort.Search(n, func(k int) bool {
			return T[k] >= J[i]
		})
		T[k] = J[i]
		L[i] = k + 1
	}

	k := 0
	for _, v := range L {
		if k < v {
			k = v
		}
	}

	seq := make([]diffPair, 2+k)
	seq[1+k] = diffPair{len(x), len(y)}
	lastj := n

	for i := n - 1; i >= 0; i-- {
		if L[i] == k && J[i] < lastj {
			seq[k] = diffPair{xi[i], yi[J[i]]}
			lastj = J[i]
			k--
		}
	}

	seq[0] = diffPair{0, 0}

	return seq
}
