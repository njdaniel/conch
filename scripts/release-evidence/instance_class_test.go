package main

import (
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestSameHostStagingEvidence(t *testing.T) {
	f := newFixture(t, "rehearsal-pass")
	link := f.addRecords("rehearsal-pass")
	d := f.candidateDeployment("staging", link)
	d.Deployment.Environment = "staging"
	f.writeRecord(4, d)
	f.save("reviewed same-host staging deployment and rehearsal")

	out := f.check(t, "")
	if !strings.Contains(out, "Staging smoke passed.") ||
		!strings.Contains(out, "Migration pass from "+previousTag) ||
		!strings.Contains(out, "Verified 4 reviewed records") ||
		strings.Contains(out, "Production baseline for staging") {
		t.Fatalf("staging evidence changed production targeting:\n%s", out)
	}
}

func TestRejectsStagingProductionTargets(t *testing.T) {
	t.Run("inventory", func(t *testing.T) {
		f := newFixture(t, "valid")
		f.addRecords("valid")
		f.writeInstance(4, "staging", "add", "2026-12-05T01:00:00Z")
		f.save("mislabelled staging inventory entry")
		f.check(t, "identifies the reserved staging instance as a production target")
	})
	t.Run("deployment", func(t *testing.T) {
		f := newFixture(t, "valid")
		link := f.addRecords("valid")
		f.writeRecord(4, f.candidateDeployment("staging", link))
		f.save("mislabelled staging deployment")
		f.check(t, "identifies the reserved staging instance as a production target")
	})
}

func TestDefectivePriorStagingEvidenceDoesNotAddProductionTargets(t *testing.T) {
	for _, kind := range []string{"baseline", "deployment"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t, "valid")
			f.addRecords("valid")
			d := f.record(kind, "")
			d.Tag = seedTag
			if kind == "baseline" {
				d.Baseline = &schema.ReleaseEvidenceBaselineV1{
					Instance: "staging", ExecutableSHA256: digest([]byte("fixture")), Time: "2026-12-05T01:00:00Z",
				}
			} else {
				d.Deployment = f.candidateDeployment("staging", "").Deployment
			}
			f.writeRecord(1, d)
			f.save("mislabelled staging " + kind + " in prior evidence")
			out := f.check(t, "")
			if !strings.Contains(out, "Warning: ignoring defective evidence directory for "+seedTag) ||
				strings.Contains(out, "Production baseline for staging") {
				t.Fatalf("defective staging evidence changed production targeting:\n%s", out)
			}
		})
	}
}
