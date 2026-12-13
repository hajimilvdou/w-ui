package version

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// --- 发布脚本使用 v主.次.补丁，允许预发布标识和构建信息。非标准标签交给管理员确认 ---
var releaseTag = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func numeric(id string) bool { return strings.Trim(id, "0123456789") == "" }

func releaseParts(tag string) (core, pre []string) {
	m := releaseTag.FindStringSubmatch(strings.TrimSpace(tag))
	if m == nil {
		return nil, nil
	}
	if m[4] != "" {
		pre = strings.Split(m[4], ".")
		for _, id := range pre {
			if len(id) > 1 && id[0] == '0' && numeric(id) {
				return nil, nil
			}
		}
	}
	return m[1:4], pre
}

func compareID(a, b string) int {
	// --- 数字标识按数值排序，不能让大版本号溢出或把 10 排到 9 之前 ---
	an, bn := numeric(a), numeric(b)
	if an != bn {
		if an {
			return -1
		}
		return 1
	}
	if an && len(a) != len(b) {
		return cmp.Compare(len(a), len(b))
	}
	return strings.Compare(a, b)
}

// ReleaseStatus 比较远端版本和当前版本。构建信息不影响顺序，未知版本不自动升级。
func ReleaseStatus(current, remote string) string {
	a, ap := releaseParts(current)
	b, bp := releaseParts(remote)
	if a == nil || b == nil {
		return "unknown"
	}
	order := slices.CompareFunc(b, a, compareID)
	if order == 0 {
		switch {
		case len(ap) == 0 && len(bp) != 0:
			return "older"
		case len(ap) != 0 && len(bp) == 0:
			return "newer"
		default:
			order = slices.CompareFunc(bp, ap, compareID)
		}
	}
	if order < 0 {
		return "older"
	}
	if order > 0 {
		return "newer"
	}
	return "same"
}
