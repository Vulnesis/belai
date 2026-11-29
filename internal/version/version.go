package version

// These are set at build time via -ldflags.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
	// Variant names the release asset family this binary belongs to: "",
	// "no-classifier", "bert-guardrails", "bert-guardrails-jailbreak", or
	// "pix-sandbox".
	// It is set at build time via -ldflags and read by selfupdate.AssetURL so
	// a guardrails binary updates to a guardrails binary.
	Variant = ""
)

// UserAgent is the User-Agent every outbound HTTP request carries: provider
// calls, Role Manager classifier turns, nonce fetches, and tool fetches alike.
// One value from one place, so a server sees the same identity and version for
// every call a session makes.
func UserAgent() string {
	return "belai/" + Version + " (+https://github.com/Vulnesis/belai)"
}

// RetiredLineMinor is the lowest minor of the retired release line. Belai's
// releases restarted at v0.0.1 on 2026-11-29; every earlier tag (v0.1.0 up
// to v0.176.3) was deleted, but binaries, caches and fleet records still
// carry those versions. A 0.MINOR version with MINOR >= 100 is from that
// line and ranks below every version of the new one. The website
// (factory-facts.ts compareBelaiVersions) and vdb-site (belai_rc_fleet.go
// compareBelaiVersions) order belai versions by the same rule.
const RetiredLineMinor = 100

// Retired reports whether major.minor is from the retired release line.
func Retired(major, minor int) bool { return major == 0 && minor >= RetiredLineMinor }

// LineCompare orders two belai versions by release line alone: -1 when a is
// from the retired line and b is not, 1 the other way round, and 0 when both
// are from the same line, where ordinary semver order decides.
func LineCompare(aMajor, aMinor, bMajor, bMinor int) int {
	ra, rb := Retired(aMajor, aMinor), Retired(bMajor, bMinor)
	switch {
	case ra == rb:
		return 0
	case ra:
		return -1
	default:
		return 1
	}
}
