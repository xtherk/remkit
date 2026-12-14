package agent

import (
	"fmt"
	"strings"
)

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

// buildUnifiedDiff computes a compact unified diff between before and after text (LF-normalized).
// For very large files, falls back to a concise prefix/suffix hunk so it stays O(1) memory/time.
func buildUnifiedDiff(name, before, after string, contextLines int) string {
	if before == after {
		return ""
	}
	if contextLines <= 0 {
		contextLines = 3
	}

	a := splitLinesPreserve(before)
	b := splitLinesPreserve(after)

	// Trim identical prefix and suffix to keep LCS small and fast.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	aEnd := len(a)
	bEnd := len(b)
	for aEnd > prefix && bEnd > prefix && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
	}

	midA := a[prefix:aEnd]
	midB := b[prefix:bEnd]

	var ops []diffOp
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: ' ', line: a[i]})
	}

	// Use DP LCS when middle section is reasonably sized; otherwise emit clean single replacement hunk.
	if len(midA)*len(midB) <= 250000 {
		ops = append(ops, lcsDiff(midA, midB)...)
	} else {
		for _, l := range midA {
			ops = append(ops, diffOp{kind: '-', line: l})
		}
		for _, l := range midB {
			ops = append(ops, diffOp{kind: '+', line: l})
		}
	}

	for i := aEnd; i < len(a); i++ {
		ops = append(ops, diffOp{kind: ' ', line: a[i]})
	}

	return formatHunks(name, ops, contextLines)
}

func splitLinesPreserve(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func lcsDiff(a, b []string) []diffOp {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		if a[i] == b[j] {
			ops = append(ops, diffOp{kind: ' ', line: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{kind: '-', line: a[i]})
			i++
		} else {
			ops = append(ops, diffOp{kind: '+', line: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{kind: '-', line: a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{kind: '+', line: b[j]})
	}
	return ops
}

func formatHunks(name string, ops []diffOp, ctx int) string {
	type indexedOp struct {
		op    diffOp
		aLine int
		bLine int
	}
	iops := make([]indexedOp, len(ops))
	aCur, bCur := 1, 1
	for i, op := range ops {
		iops[i] = indexedOp{op: op, aLine: aCur, bLine: bCur}
		switch op.kind {
		case ' ':
			aCur++
			bCur++
		case '-':
			aCur++
		case '+':
			bCur++
		}
	}

	// Find change ranges and merge hunks within 2*ctx lines.
	type span struct{ start, end int }
	var hunks []span
	for i, io := range iops {
		if io.op.kind == ' ' {
			continue
		}
		s := i - ctx
		if s < 0 {
			s = 0
		}
		e := i + ctx + 1
		if e > len(iops) {
			e = len(iops)
		}
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			if e > hunks[len(hunks)-1].end {
				hunks[len(hunks)-1].end = e
			}
		} else {
			hunks = append(hunks, span{start: s, end: e})
		}
	}
	if len(hunks) == 0 {
		return ""
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", name, name)
	for _, h := range hunks {
		aStart := iops[h.start].aLine
		bStart := iops[h.start].bLine
		aCount, bCount := 0, 0
		for i := h.start; i < h.end; i++ {
			switch iops[i].op.kind {
			case ' ':
				aCount++
				bCount++
			case '-':
				aCount++
			case '+':
				bCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", aStart, aCount, bStart, bCount)
		for i := h.start; i < h.end; i++ {
			out.WriteByte(iops[i].op.kind)
			out.WriteString(iops[i].op.line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}
