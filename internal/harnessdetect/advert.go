package harnessdetect

import (
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/intconv"
	"github.com/vulnesis/belai/internal/sanitize"
)

// Advert maps detected harnesses onto the host advert: identifiers, states
// and the registry's own lists, never a value.
func Advert(list []Harness) []*nodev1.Harness {
	var out []*nodev1.Harness
	for _, h := range list {
		a := &nodev1.Harness{Id: h.ID, Name: h.Name, Version: h.Version, State: h.State, Detail: h.Detail,
			Resume: h.Resume, A2A: h.A2A, A2AVia: h.A2AVia, LoggedIn: h.LoggedIn, Modes: h.Modes, Transcript: h.Transcript,
			AllowKeys: h.AllowKeys, Path: h.Path, VersionHash: h.VersionHash, ProbedAtMs: h.ProbedAt, Conf: h.Conf,
			Kill: h.Kill, Asks: h.Asks, Named: h.Named, Continuity: h.Continuity, StartupP50Ms: h.StartupP50MS,
			StartupP95Ms: h.StartupP95MS, StartupSamples: intconv.U32(h.Samples), StartupMeasuredAtMs: h.MeasuredAt}
		for _, c := range h.Caveats {
			a.Caveats = append(a.Caveats, &nodev1.HarnessCaveat{Code: sanitize.Ident(c.Code, 40), Note: sanitize.Line(c.Note, 200)})
		}
		if r, ok := harness.ByID(h.ID); ok && r.Launch != nil {
			a.GrantEnv = r.Launch.GrantEnv
		}
		out = append(out, a)
	}
	return out
}

// DefaultAdvert is the process's catalog as advertised, with when it was
// detected: a process that has not detected yet advertises the last
// detection kept under globalDir (DetectFile), so no advert after Hello is
// empty while a list is known.
func DefaultAdvert(globalDir string) ([]*nodev1.Harness, int64) {
	if globalDir != "" {
		Default.Preload(DetectFile(globalDir))
	}
	return Advert(Default.All()), Default.ProbedAt()
}
