// Copyright 2022 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Adapted from Go's src/internal/diff/diff.go (go1.27.4, lines 189-261): Russ Cox's
// O(n log n) anchored diff using Szymanski's Algorithm A. Between unique anchors,
// small gaps are diffed with exact LCS so repeated lines stay minimal and output
// matches the previous quadratic LCS diff while keeping memory bounded on huge files.

package evalkit

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

type diffPair struct{ x, y int }

type diffOp struct {
	kind byte
	text string
	i, j int
}

// maxGapCells bounds the int32 LCS DP table (~16 MiB at 4M cells). Inputs
// whose unshared tail fits within this bound use exact LCS directly (preserving
// the previous diff output identically); larger inputs anchor with tgs first
// and run exact LCS inside each gap between anchors.
const maxGapCells = 4_000_000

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

	ops := make([]diffOp, 0, max(len(x), len(y)))

	// Common prefix never changes left-to-right greedy LCS tie-breaking.
	p := 0
	for p < len(x) && p < len(y) && x[p] == y[p] {
		ops = append(ops, diffOp{' ', x[p], p, p})
		p++
	}

	if int64(len(x)-p)*int64(len(y)-p) <= maxGapCells {
		ops = appendGapOps(ops, x, y, diffPair{p, p}, diffPair{len(x), len(y)})

		return formatHunks(ops)
	}

	done := diffPair{p, p}

	for _, m := range tgs(x[p:], y[p:]) {
		m.x += p
		m.y += p

		if m.x < done.x || m.y < done.y {
			continue
		}

		start := m
		if int64(start.x-done.x)*int64(start.y-done.y) > maxGapCells {
			for start.x > done.x && start.y > done.y && x[start.x-1] == y[start.y-1] {
				start.x--
				start.y--
			}
		}

		ops = appendGapOps(ops, x, y, done, start)

		end := m
		for end.x < len(x) && end.y < len(y) && x[end.x] == y[end.y] {
			end.x++
			end.y++
		}

		for i, j := start.x, start.y; i < end.x; i, j = i+1, j+1 {
			ops = append(ops, diffOp{' ', x[i], i, j})
		}

		done = end
	}

	return formatHunks(ops)
}

// appendGapOps appends diff operations for x[from.x:to.x] vs y[from.y:to.y].
// Uses exact LCS when the table fits within maxGapCells so repeated lines in
// changed regions are matched minimally; falls back to delete+insert otherwise.
func appendGapOps(ops []diffOp, x, y []string, from, to diffPair) []diffOp {
	a, b := x[from.x:to.x], y[from.y:to.y]
	if len(a) == 0 && len(b) == 0 {
		return ops
	}

	if len(a) == 0 {
		for j, s := range b {
			ops = append(ops, diffOp{'+', s, from.x, from.y + j})
		}

		return ops
	}

	if len(b) == 0 {
		for i, s := range a {
			ops = append(ops, diffOp{'-', s, from.x + i, from.y})
		}

		return ops
	}

	if int64(len(a))*int64(len(b)) > maxGapCells {
		for i, s := range a {
			ops = append(ops, diffOp{'-', s, from.x + i, from.y})
		}

		for j, s := range b {
			ops = append(ops, diffOp{'+', s, to.x, from.y + j})
		}

		return ops
	}

	// Single contiguous backing slice for the (len(a)+1)*(len(b)+1) LCS table.
	cols := len(b) + 1
	lcs := make([]int32, (len(a)+1)*cols)

	for i := len(a) - 1; i >= 0; i-- {
		row := i * cols
		nextRow := (i + 1) * cols

		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[row+j] = lcs[nextRow+j+1] + 1
			} else {
				lcs[row+j] = max(lcs[nextRow+j], lcs[row+j+1])
			}
		}
	}

	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i], from.x + i, from.y + j})
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || lcs[(i+1)*cols+j] >= lcs[i*cols+j+1]):
			ops = append(ops, diffOp{'-', a[i], from.x + i, from.y + j})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j], from.x + i, from.y + j})
			j++
		}
	}

	return ops
}

func formatHunks(ops []diffOp) (string, int, int) {
	const context = 3

	var (
		out        strings.Builder
		adds, dels int
	)

	for k := 0; k < len(ops); {
		if ops[k].kind == ' ' {
			k++

			continue
		}

		start := max(k-context, 0)
		end := k

		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++

				continue
			}

			run := end
			for run < len(ops) && ops[run].kind == ' ' {
				run++
			}

			if run-end > 2*context || run == len(ops) {
				end = min(end+context, len(ops))

				break
			}

			end = run
		}

		var (
			oldN, newN int
			body       strings.Builder
		)

		for _, o := range ops[start:end] {
			body.WriteByte(o.kind)
			body.WriteString(o.text)
			body.WriteByte('\n')

			switch o.kind {
			case ' ':
				oldN++
				newN++
			case '-':
				oldN++
				dels++
			case '+':
				newN++
				adds++
			}
		}

		oldStart, newStart := ops[start].i+1, ops[start].j+1
		if oldN == 0 {
			oldStart--
		}

		if newN == 0 {
			newStart--
		}

		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s", oldStart, oldN, newStart, newN, body.String())

		k = end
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
