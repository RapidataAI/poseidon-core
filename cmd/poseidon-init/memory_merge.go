package main

import (
	"slices"
	"strings"
)

// maxMergeCells caps the line-matching table; a pair of files past it keeps the local version.
const maxMergeCells = 4 << 20

// mergeLines merges two edits of one memory file by line. Without the text both started from, the
// lines they share stand in for it. Where both changed the same lines, both versions are kept,
// remote first, as a union merge does: a memory line is never dropped.
func mergeLines(base *string, local, remote string) (string, bool) {
	l, r := splitLines(local), splitLines(remote)
	var b []string
	if base != nil {
		b = splitLines(*base)
	} else {
		m, ok := matchLines(l, r)
		if !ok {
			return local, false
		}
		for i, j := range m {
			if j >= 0 {
				b = append(b, l[i])
			}
		}
	}
	ml, ok1 := matchLines(b, l)
	mr, ok2 := matchLines(b, r)
	if !ok1 || !ok2 {
		return local, false
	}
	var out []string
	i, li, ri := 0, 0, 0
	for {
		k := i
		for k < len(b) && (ml[k] < 0 || mr[k] < 0) {
			k++
		}
		lk, rk := len(l), len(r)
		if k < len(b) {
			lk, rk = ml[k], mr[k]
		}
		out = append(out, resolve(b[i:k], l[li:lk], r[ri:rk])...)
		if k == len(b) {
			break
		}
		out = append(out, b[k])
		i, li, ri = k+1, lk+1, rk+1
	}
	merged := strings.Join(out, "")
	if local != "" && !strings.HasSuffix(local, "\n") {
		merged = strings.TrimSuffix(merged, "\n")
	}
	return merged, true
}

func resolve(base, local, remote []string) []string {
	switch {
	case slices.Equal(base, local):
		return remote
	case slices.Equal(base, remote), slices.Equal(local, remote):
		return local
	}
	seen := map[string]bool{}
	for _, s := range remote {
		seen[s] = true
	}
	out := append([]string{}, remote...)
	for _, s := range local {
		if !seen[s] || strings.TrimSpace(s) == "" {
			out = append(out, s)
		}
	}
	return out
}

// splitLines splits s into lines that each end in a newline.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	} else {
		lines[len(lines)-1] += "\n"
	}
	return lines
}

// matchLines pairs a longest common subsequence of a and b: m[i] is b's index for a[i], or -1.
func matchLines(a, b []string) ([]int, bool) {
	m := make([]int, len(a))
	for i := range m {
		m[i] = -1
	}
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		m[pre] = pre
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		m[len(a)-1-suf] = len(b) - 1 - suf
		suf++
	}
	x, y := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if (len(x)+1)*(len(y)+1) > maxMergeCells {
		return nil, false
	}
	w := len(y) + 1
	dp := make([]int32, (len(x)+1)*w)
	for i, xi := range slices.Backward(x) {
		for j, yj := range slices.Backward(y) {
			if xi == yj {
				dp[i*w+j] = dp[(i+1)*w+j+1] + 1
			} else {
				dp[i*w+j] = max(dp[(i+1)*w+j], dp[i*w+j+1])
			}
		}
	}
	for i, j := 0, 0; i < len(x) && j < len(y); {
		switch {
		case x[i] == y[j]:
			m[pre+i] = pre + j
			i, j = i+1, j+1
		case dp[(i+1)*w+j] >= dp[i*w+j+1]:
			i++
		default:
			j++
		}
	}
	return m, true
}
