// Package version holds the pure version parsing, formatting, and comparison
// helpers used to read agent `--version` output, registry "latest" lookups, and
// to decide whether an installed version is outdated. Everything here is pure
// (no process/IO) and independently testable.
package version

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var (
	semverTokenRe = regexp.MustCompile(`(?i)\bv?\d+\.\d+(?:\.\d+)*(?:-[0-9a-z.-]+)?(?:\+[0-9a-z.-]+)?\b`)
	// CSI, OSC, then the short forms such as ESC(B, ESC7, and ESC=.
	ansiEscapeRe = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]+[0-~]|[0-Z\\^-~])`)
)

// StripANSI removes terminal escape sequences from s.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	return ansiEscapeRe.ReplaceAllString(s, "")
}

// ExtractToken returns the first semver-like token in s.
func ExtractToken(s string) (string, bool) {
	s = strings.TrimSpace(StripANSI(s))
	if s == "" {
		return "", false
	}
	if match := semverTokenRe.FindString(s); match != "" {
		return match, true
	}
	return "", false
}

// FormatWithToken substitutes newVersion for the version token found in before,
// preserving surrounding text (e.g. "codex-cli 0.90.0" -> "codex-cli 0.98.0").
func FormatWithToken(before, newVersion string) string {
	newVersion = strings.TrimSpace(newVersion)
	if newVersion == "" {
		return ""
	}
	before = strings.TrimSpace(before)
	if before == "" {
		return newVersion
	}
	token, ok := ExtractToken(before)
	if !ok {
		return newVersion
	}
	if len(token) > 0 && (token[0] == 'v' || token[0] == 'V') && !strings.HasPrefix(strings.ToLower(newVersion), "v") {
		newVersion = token[:1] + newVersion
	}
	return strings.Replace(before, token, newVersion, 1)
}

// Short returns just the version from a decorated `--version` line, for
// display: "2.1.354 (Claude Code)" -> "2.1.354". A later token that extends the
// first is the more specific release identifier ("0.1.0 (0.1.0-R708.1)" ->
// "0.1.0-R708.1"). Text without a version token is returned unchanged.
func Short(s string) string {
	s = strings.TrimSpace(StripANSI(s))
	tokens := semverTokenRe.FindAllString(s, -1)
	if len(tokens) == 0 {
		return s
	}
	short := tokens[0]
	for _, token := range tokens[1:] {
		if strings.HasPrefix(token, short+"-") {
			short = token
		}
	}
	return short
}

// Change returns the two versions to display for a move from before to after.
// They are equal when nothing moved. When only a secondary version did, such as
// "1.0.0 (node 24.1.0)" -> "1.0.0 (node 24.2.0)", the full text is kept so the
// difference stays visible.
func Change(before, after string) (from, to string) {
	from, to = Short(before), Short(after)
	if from == to && !Same(before, after) {
		return strings.TrimSpace(StripANSI(before)), strings.TrimSpace(StripANSI(after))
	}
	return from, to
}

// Same reports whether two parsed `--version` outputs denote the same version.
// Exact string equality counts; otherwise both must contain the same sequence
// of version tokens. Tools decorate the version with state that toggles between
// invocations (e.g. grok appends " [stable]" only while its update-check cache
// is fresh), so raw output equality would misreport an unchanged agent as
// updated. Comparing every token also preserves release identifiers emitted as
// a second version, such as Muse Code's 0.1.0-R708.1.
func Same(a, b string) bool {
	if a == b {
		return true
	}
	at := semverTokenRe.FindAllString(StripANSI(a), -1)
	bt := semverTokenRe.FindAllString(StripANSI(b), -1)
	if len(at) == 0 || len(at) != len(bt) {
		return false
	}
	for i := range at {
		if at[i] != bt[i] {
			return false
		}
	}
	return true
}

// ParseOutput parses a `--version` command's combined output into a clean
// version string, preferring a line that is just a version (last wins, since
// tools print banners first and the version last), then the first line
// containing a version token (so leading runtime warnings don't shadow a
// labeled version like "codex-cli 0.178.0"), and finally the first non-empty
// line.
func ParseOutput(out string) string {
	trimmed := strings.TrimSpace(StripANSI(out))
	if trimmed == "" {
		return ""
	}
	first := ""
	withToken := ""
	versionOnly := ""
	for line := range strings.Lines(trimmed) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if first == "" {
			first = line
		}
		if isVersionOnlyLine(line) {
			versionOnly = line
		} else if withToken == "" {
			if _, ok := ExtractToken(line); ok {
				withToken = line
			}
		}
	}
	if versionOnly != "" {
		return versionOnly
	}
	if withToken != "" {
		return withToken
	}
	if first == "unknown" {
		return ""
	}
	return first
}

// isVersionOnlyLine reports whether line is nothing but a version.
func isVersionOnlyLine(line string) bool {
	if token, ok := ExtractToken(line); ok && token == line {
		return true
	}
	return isDottedNumeric(line)
}

func trimVPrefix(s string) string {
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		return s[1:]
	}
	return s
}

// isDottedNumeric reports whether line is dot-separated decimal components
// (at least two), optionally prefixed with "v" or "V".
func isDottedNumeric(line string) bool {
	line = trimVPrefix(line)
	parts := strings.Split(line, ".")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// ParseLatest pulls the version out of a registry query's stdout. It prefers a
// line whose entire content is a single version token - the normal single-field
// output of `npm view dist-tags.latest` and friends - so advisory banner lines
// are ignored whether the tool prints them before or after the version. It only
// falls back to an embedded token when no standalone line exists.
func ParseLatest(out string) string {
	cleaned := StripANSI(out)
	for line := range strings.Lines(cleaned) {
		s := strings.Trim(strings.TrimSpace(line), "\"'")
		if s == "" {
			continue
		}
		if token, ok := ExtractToken(s); ok && token == s {
			return token
		}
	}
	for line := range strings.Lines(cleaned) {
		s := strings.Trim(strings.TrimSpace(line), "\"'")
		if token, ok := ExtractToken(s); ok {
			return token
		}
	}
	return ""
}

// ParseBunJSON extracts the top-level version from `bun info --json` output,
// which may be a JSON scalar ("6.0.3") or the full manifest object.
func ParseBunJSON(out string) string {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return ""
	}
	var scalar string
	if err := json.Unmarshal([]byte(trimmed), &scalar); err == nil {
		if token, ok := ExtractToken(scalar); ok {
			return token
		}
	}
	var obj struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj.Version != "" {
		if token, ok := ExtractToken(obj.Version); ok {
			return token
		}
	}
	return ""
}

// ParseBrewLatest extracts the stable version from `brew info --json=v2` output.
func ParseBrewLatest(out string) string {
	var payload struct {
		Formulae []struct {
			Versions struct {
				Stable string `json:"stable"`
			} `json:"versions"`
		} `json:"formulae"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		return ""
	}
	if len(payload.Formulae) == 0 {
		return ""
	}
	if token, ok := ExtractToken(payload.Formulae[0].Versions.Stable); ok {
		return token
	}
	return ""
}

// Compare orders two version tokens: <0 if a is older, 0 if equal, >0 if a is
// newer. It compares numeric base components (missing trailing components are
// zero, so "1.2" == "1.2.0"); on an equal base, a release outranks a prerelease
// and prerelease tails follow SemVer precedence (spec item 11). Build metadata
// is ignored. Intentionally lightweight (no semver dependency).
func Compare(a, b string) int {
	abase, apre := splitVersion(a)
	bbase, bpre := splitVersion(b)
	ac, bc := numericComponents(abase), numericComponents(bbase)
	for i := 0; i < len(ac) || i < len(bc); i++ {
		var x, y int
		if i < len(ac) {
			x = ac[i]
		}
		if i < len(bc) {
			y = bc[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case apre == "" && bpre == "":
		return 0
	case apre == "": // a is a release, b a prerelease of the same base -> a newer
		return 1
	case bpre == "": // a is a prerelease, b the released version -> a older
		return -1
	default:
		return comparePrerelease(apre, bpre)
	}
}

// splitVersion strips a leading "v"/"V" and build metadata (which semver says
// must be ignored for precedence), then separates the numeric base from any
// prerelease tail.
func splitVersion(v string) (base, pre string) {
	v = trimVPrefix(strings.TrimSpace(v))
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	if i := strings.IndexByte(v, '-'); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, ""
}

// comparePrerelease orders two non-empty prerelease tails per SemVer spec item
// 11: dot-separated identifiers compare left to right, numeric identifiers
// compare numerically (so "rc.9" < "rc.10"), a numeric identifier always sorts
// below an alphanumeric one, alphanumeric identifiers compare ASCII-lexically,
// and when every shared identifier is equal the shorter tail sorts first.
func comparePrerelease(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, y := as[i], bs[i]
		if x == y {
			continue
		}
		xn, xok := numericIdentifier(x)
		yn, yok := numericIdentifier(y)
		switch {
		case xok && yok:
			if xn < yn {
				return -1
			}
			return 1
		case xok:
			return -1
		case yok:
			return 1
		case x < y:
			return -1
		default:
			return 1
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	default:
		return 0
	}
}

// numericIdentifier parses a prerelease identifier as a decimal number,
// reporting false for alphanumeric identifiers (and empty ones).
func numericIdentifier(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

func numericComponents(base string) []int {
	parts := strings.Split(base, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			// Deliberate: a malformed component ("1.x.3") maps to 0 so Compare
			// stays total over arbitrary tool output instead of failing.
			n = 0
		}
		out = append(out, n)
	}
	return out
}
