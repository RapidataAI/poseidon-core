package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// toolDigest keeps what the gateway's tool log reads (gateway/internal/tooluse), every text cut: a command's
// output to its tail, a file, page or answer to its head, an edit's patch to 200 lines.
func toolDigest(input, output any, toolErr string) (in, resp map[string]any) {
	in = map[string]any{}
	if obj, ok := input.(map[string]any); ok {
		in, _ = boundJSON(obj, 4000).(map[string]any)
		if b, _ := json.Marshal(in); len(b) > 32000 {
			in, _ = boundJSON(obj, 400).(map[string]any)
		}
		if c, ok := obj["content"].(string); ok {
			in["writtenLines"] = strings.Count(c, "\n") + 1
		}
	}
	switch r := output.(type) {
	case map[string]any:
		resp = digestResponse(r)
	case string:
		resp = map[string]any{"stdout": cutTail(r, 4000)}
	case []any:
		resp = map[string]any{"text": cutHead(blocksText(r), 4000)}
	default:
		resp = map[string]any{}
	}
	if toolErr != "" {
		resp["isError"] = true
		if resp["stderr"] == nil {
			resp["stderr"] = cutTail(toolErr, 1500)
		}
	}
	return in, resp
}

func digestResponse(r map[string]any) map[string]any {
	file, _ := r["file"].(map[string]any)
	out := map[string]any{
		"numLines":    or(file["numLines"], r["numLines"]),
		"numFiles":    r["numFiles"],
		"numMatches":  r["numMatches"],
		"interrupted": r["interrupted"],
		"exitCode":    or(r["exitCode"], r["exit_code"]),
		"isError":     or(r["is_error"], r["isError"]),
	}
	if s, ok := or(r["stdout"], r["output"]).(string); ok {
		out["stdout"] = cutTail(s, 4000)
	}
	if s, ok := r["stderr"].(string); ok {
		out["stderr"] = cutTail(s, 1500)
	}
	text := or(file["content"], r["result"])
	if text == nil {
		if s := blocksText(r["content"]); s != "" {
			text = s
		}
	}
	if s, ok := text.(string); ok {
		out["text"] = cutHead(s, 4000)
	}
	if names, ok := r["filenames"].([]any); ok {
		var keep []any
		for _, n := range names[:min(len(names), 100)] {
			if s, ok := n.(string); ok {
				keep = append(keep, s)
			}
		}
		out["filenames"] = keep
	}
	var patch []any
	adds, dels := 0, 0
	hunks, _ := r["structuredPatch"].([]any)
	for _, h := range hunks {
		hunk, _ := h.(map[string]any)
		if hunk == nil {
			continue
		}
		patch = append(patch, fmt.Sprintf("@@ -%v,%v +%v,%v @@",
			jqNum(hunk["oldStart"]), jqNum(hunk["oldLines"]), jqNum(hunk["newStart"]), jqNum(hunk["newLines"])))
		lines, _ := hunk["lines"].([]any)
		for _, l := range lines {
			s, _ := l.(string)
			patch = append(patch, cutHead(s, 240))
			switch {
			case strings.HasPrefix(s, "+"):
				adds++
			case strings.HasPrefix(s, "-"):
				dels++
			}
		}
	}
	out["patch"] = patch[:min(len(patch), 200)]
	out["additions"], out["deletions"] = adds, dels
	for k, v := range out {
		if empty(v) {
			delete(out, k)
		}
	}
	return out
}

// or is jq's `//`: the first value neither null nor false.
func or(vs ...any) any {
	for _, v := range vs {
		if v != nil && v != false {
			return v
		}
	}
	return nil
}

func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case bool:
		return !x
	case int:
		return x == 0
	case float64:
		return x == 0
	case []any:
		return len(x) == 0
	}
	return false
}

// jqNum prints a JSON number as jq interpolates it: integral values without a fraction.
func jqNum(v any) any {
	if f, ok := v.(float64); ok && f == math.Trunc(f) {
		return int64(f)
	}
	if v == nil {
		return "null"
	}
	return v
}

// blocksText is a content value as text: a string, or the text of each block of an array.
func blocksText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var parts []string
		for _, b := range x {
			if o, ok := b.(map[string]any); ok {
				b = o["text"]
			}
			if s, ok := b.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// boundJSON cuts every string in v to n bytes' worth of runes and every array to 30 items.
func boundJSON(v any, n int) any {
	switch x := v.(type) {
	case string:
		return cutHead(x, n)
	case []any:
		out := make([]any, 0, min(len(x), 30))
		for _, e := range x[:min(len(x), 30)] {
			out = append(out, boundJSON(e, n))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = boundJSON(e, n)
		}
		return out
	}
	return v
}

func cutHead(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func cutTail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}
