package advisories

import (
	"cmp"
	"strconv"
	"strings"

	"meow/internal/core/sys"
)

// NormalizeUpstream strips package epochs (e.g. "1:") and distro/packaging
// suffixes (e.g. "-1~bookworm", "-1+ubuntu24.04.1+deb.sury.org+1", "+dfsg-1",
// ".el9") and returns a clean numeric dotted version such as "1.26.2".
func NormalizeUpstream(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, ':'); i > 0 && isAllDigits(s[:i]) {
		s = s[i+1:]
	}
	if len(s) > 1 && (s[0] == 'v' || s[0] == 'V') && isDigit(s[1]) {
		s = s[1:]
	}
	if i := strings.IndexAny(s, "-+~"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return ""
	}

	parts := strings.Split(s, ".")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		digits := leadingDigits(p)
		if digits == "" {
			break
		}
		out = append(out, digits)
		if len(digits) < len(p) {
			break
		}
	}
	return strings.Join(out, ".")
}

// CompareUpstream compares two upstream dotted numeric versions, treating
// missing trailing segments as zero (e.g. "8.3" == "8.3.0").
func CompareUpstream(a, b string) int {
	na := NormalizeUpstream(a)
	nb := NormalizeUpstream(b)
	if na == nb {
		return 0
	}

	var sa, sb []string
	if na != "" {
		sa = strings.Split(na, ".")
	}
	if nb != "" {
		sb = strings.Split(nb, ".")
	}

	n := max(len(sa), len(sb))
	for i := range n {
		pa := "0"
		if i < len(sa) {
			pa = sa[i]
		}
		pb := "0"
		if i < len(sb) {
			pb = sb[i]
		}
		if c := compareDigitStrings(pa, pb); c != 0 {
			return c
		}
	}
	return 0
}

// CompareDebian compares two Debian package versions using the dpkg algorithm:
// epoch (':') -> upstream -> debian revision (last '-'), where '~' sorts before
// everything including end-of-string and non-digit/digit segments alternate.
func CompareDebian(a, b string) int {
	ea, ua, ra := splitEVR(a)
	eb, ub, rb := splitEVR(b)
	if c := compareDigitStrings(ea, eb); c != 0 {
		return c
	}
	if c := dpkgVercmp(ua, ub); c != 0 {
		return c
	}
	return dpkgVercmp(ra, rb)
}

// CompareRPM compares two RPM EVR strings using the rpmvercmp algorithm:
// epoch (':') -> version -> release ('-'), where '~' sorts before everything,
// '^' sorts after end-of-string, and digits outrank alphabetic segments.
func CompareRPM(a, b string) int {
	ea, va, ra := splitEVR(a)
	eb, vb, rb := splitEVR(b)
	if c := compareDigitStrings(ea, eb); c != 0 {
		return c
	}
	if c := rpmVercmp(va, vb); c != 0 {
		return c
	}
	return rpmVercmp(ra, rb)
}

// DistroEcosystem maps OSInfo to a canonical lowercase ecosystem key matching
// Feed.Distro (e.g. "debian:12", "ubuntu:24.04", "almalinux:9", "rocky:9").
func DistroEcosystem(info sys.OSInfo) string {
	id := strings.ToLower(strings.TrimSpace(info.ID))
	if id == "" {
		return ""
	}
	ver := strings.TrimSpace(info.Version)

	switch id {
	case "ubuntu":
		parts := strings.Split(ver, ".")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return id + ":" + parts[0] + "." + parts[1]
		}
		if ver != "" {
			return id + ":" + ver
		}
		if info.Major > 0 {
			return id + ":" + strconv.Itoa(info.Major)
		}
		return id
	case "debian", "almalinux", "rocky", "rhel", "centos":
		major, _, _ := strings.Cut(ver, ".")
		if major == "" && info.Major > 0 {
			major = strconv.Itoa(info.Major)
		}
		if major != "" {
			return id + ":" + major
		}
		return id
	default:
		if ver != "" {
			return id + ":" + ver
		}
		return id
	}
}

func splitEVR(v string) (epoch, ver, rel string) {
	v = strings.TrimSpace(v)
	epoch = "0"
	if i := strings.IndexByte(v, ':'); i >= 0 {
		if i > 0 && isAllDigits(v[:i]) {
			epoch = v[:i]
		}
		v = v[i+1:]
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func dpkgVercmp(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) || ib < len(b) {
		// Compare non-digit segment character-by-character.
		for (ia < len(a) && !isDigit(a[ia])) || (ib < len(b) && !isDigit(b[ib])) {
			oa := 0
			if ia < len(a) && !isDigit(a[ia]) {
				oa = dpkgOrder(a[ia])
			}
			ob := 0
			if ib < len(b) && !isDigit(b[ib]) {
				ob = dpkgOrder(b[ib])
			}
			if oa != ob {
				return cmp.Compare(oa, ob)
			}
			if ia < len(a) && !isDigit(a[ia]) {
				ia++
			}
			if ib < len(b) && !isDigit(b[ib]) {
				ib++
			}
		}

		// Compare numeric segment.
		startA := ia
		for ia < len(a) && isDigit(a[ia]) {
			ia++
		}
		startB := ib
		for ib < len(b) && isDigit(b[ib]) {
			ib++
		}
		if c := compareDigitStrings(a[startA:ia], b[startB:ib]); c != 0 {
			return c
		}
	}
	return 0
}

func dpkgOrder(c byte) int {
	switch {
	case isDigit(c):
		return 0
	case isAlpha(c):
		return int(c)
	case c == '~':
		return -1
	default:
		return int(c) + 256
	}
}

func rpmVercmp(a, b string) int {
	if a == b {
		return 0
	}
	ia, ib := 0, 0
	for ia < len(a) || ib < len(b) {
		for ia < len(a) && !isAlnum(a[ia]) && a[ia] != '~' && a[ia] != '^' {
			ia++
		}
		for ib < len(b) && !isAlnum(b[ib]) && b[ib] != '~' && b[ib] != '^' {
			ib++
		}

		// '~' sorts before everything, including end-of-string.
		aTilde := ia < len(a) && a[ia] == '~'
		bTilde := ib < len(b) && b[ib] == '~'
		if aTilde || bTilde {
			if !aTilde {
				return 1
			}
			if !bTilde {
				return -1
			}
			ia++
			ib++
			continue
		}

		// '^' sorts after end-of-string, before the next version component.
		aCaret := ia < len(a) && a[ia] == '^'
		bCaret := ib < len(b) && b[ib] == '^'
		if aCaret || bCaret {
			if ia == len(a) {
				return -1
			}
			if ib == len(b) {
				return 1
			}
			if !aCaret {
				return 1
			}
			if !bCaret {
				return -1
			}
			ia++
			ib++
			continue
		}

		if ia == len(a) || ib == len(b) {
			break
		}

		aIsNum := isDigit(a[ia])
		bIsNum := isDigit(b[ib])
		if aIsNum != bIsNum {
			if aIsNum {
				return 1
			}
			return -1
		}

		startA, startB := ia, ib
		if aIsNum {
			for ia < len(a) && isDigit(a[ia]) {
				ia++
			}
			for ib < len(b) && isDigit(b[ib]) {
				ib++
			}
			if c := compareDigitStrings(a[startA:ia], b[startB:ib]); c != 0 {
				return c
			}
		} else {
			for ia < len(a) && isAlpha(a[ia]) {
				ia++
			}
			for ib < len(b) && isAlpha(b[ib]) {
				ib++
			}
			if c := strings.Compare(a[startA:ia], b[startB:ib]); c != 0 {
				return c
			}
		}
	}

	if ia == len(a) && ib == len(b) {
		return 0
	}
	if ia == len(a) {
		return -1
	}
	return 1
}

func compareDigitStrings(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i]
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isAlnum(c byte) bool {
	return isDigit(c) || isAlpha(c)
}
