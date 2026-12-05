// Package jx 是各渠道共用的 JSON 宽松取值工具。
// 上游返回的字段名/类型经常不一致（数字/字符串混用、层级不同），这里集中兜底。
package jx

import (
	"strconv"
	"strings"
)

// Map 断言为对象。
func Map(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// Str 取字符串字段。
func Str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// StrAny 取字符串字段，数字/布尔会转成字符串。
func StrAny(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

// Int 取整数字段（兼容 float64 / 字符串），按候选键顺序返回第一个非零值。
func Int(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if m == nil {
			return 0
		}
		switch v := m[k].(type) {
		case float64:
			return int(v)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return 0
}

// Int64 取 int64。
func Int64(m map[string]any, k string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[k].(type) {
	case float64:
		return int64(v)
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// Float 取浮点数。
func Float(m map[string]any, k string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	switch v := m[k].(type) {
	case float64:
		return v, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// Bool 取布尔字段。
func Bool(m map[string]any, k string) bool {
	if m == nil {
		return false
	}
	v, _ := m[k].(bool)
	return v
}

// Arr 取数组。
func Arr(m map[string]any, k string) []any {
	if m == nil {
		return nil
	}
	a, _ := m[k].([]any)
	return a
}

// Maps 取对象数组。
func Maps(m map[string]any, k string) []map[string]any {
	return ToMaps(Arr(m, k))
}

// ToMaps 把 []any 转成 []map[string]any。
func ToMaps(arr []any) []map[string]any {
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if mm, ok := x.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// At 按 "a.b.c" 路径取值。
func At(root map[string]any, path string) any {
	var cur any = root
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[seg]
		if !ok {
			return nil
		}
	}
	return cur
}

// PickMaps 按候选路径取第一个能拿到的对象数组。
func PickMaps(root map[string]any, paths ...string) []map[string]any {
	for _, p := range paths {
		if arr, ok := At(root, p).([]any); ok {
			return ToMaps(arr)
		}
	}
	return nil
}

// StrList 取字符串数组（过滤空值）。
func StrList(m map[string]any, k string) []string {
	var out []string
	for _, x := range Arr(m, k) {
		if s, ok := x.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// HasStrIn 判断数组字段里是否包含某个值。
func HasStrIn(m map[string]any, k, want string) bool {
	for _, s := range StrList(m, k) {
		if s == want {
			return true
		}
	}
	return false
}

// StrIn 判断字符串数组中是否包含 want。
func StrIn(arr []string, want string) bool {
	for _, s := range arr {
		if s == want {
			return true
		}
	}
	return false
}
