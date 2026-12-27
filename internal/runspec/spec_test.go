package runspec

import (
	"bytes"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestNewCanonicalizesAndHashesEquivalentSpecs(t *testing.T) {
	first := validDocument()
	first.Target.Spec.Labels = map[string]string{"zone": "a", "environment": "test"}
	first.RecoveryTarget = model.RecoveryTarget{
		Type:     model.RecoveryTargetTimestamp,
		Value:    "2026-07-21T10:30:00+05:00",
		Timeline: "0002",
	}
	first.Policy = model.RecoveryPolicy{MaximumRTO: "60m", MaximumBackupAge: "24h"}
	second := validDocument()
	second.Target.Spec.Labels = map[string]string{"environment": "test", "zone": "a"}
	second.RecoveryTarget = model.RecoveryTarget{
		Type:     model.RecoveryTargetTimestamp,
		Value:    "2026-07-21T05:30:00Z",
		Timeline: "2",
	}
	second.Policy = model.RecoveryPolicy{MaximumRTO: "1h", MaximumBackupAge: "1440m"}

	firstSpec, err := New(first)
	if err != nil {
		t.Fatalf("New(first) error = %v", err)
	}
	secondSpec, err := New(second)
	if err != nil {
		t.Fatalf("New(second) error = %v", err)
	}
	if firstSpec.Digest() != secondSpec.Digest() {
		t.Fatalf("equivalent specs have different digests: %q != %q", firstSpec.Digest(), secondSpec.Digest())
	}
	if !bytes.Equal(firstSpec.CanonicalJSON(), secondSpec.CanonicalJSON()) {
		t.Fatalf("equivalent specs have different canonical JSON:\n%s\n%s", firstSpec.CanonicalJSON(), secondSpec.CanonicalJSON())
	}
	if !ValidDigest(firstSpec.Digest()) {
		t.Fatalf("invalid digest %q", firstSpec.Digest())
	}
	if got := firstSpec.Document().RecoveryTarget.Value; got != "2026-07-21T05:30:00Z" {
		t.Fatalf("canonical timestamp = %q", got)
	}
	if got := firstSpec.Document().Policy; got.MaximumRTO != "1h0m0s" || got.MaximumBackupAge != "24h0m0s" {
		t.Fatalf("canonical policy = %#v", got)
	}
}

func TestSpecOwnsDefensiveCopies(t *testing.T) {
	document := validDocument()
	document.Target.Spec.Labels = map[string]string{"environment": "test"}
	spec, err := New(document)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	wantDigest := spec.Digest()
	wantJSON := string(spec.CanonicalJSON())

	document.Target.Spec.Labels["environment"] = "mutated"
	document.ProbeProfile.Probes[0].Name = "mutated"
	exposed := spec.Document()
	exposed.Target.Spec.Labels["environment"] = "also-mutated"
	exposed.ProbeProfile.Probes[0].Name = "also-mutated"
	canonical := spec.CanonicalJSON()
	canonical[0] = '['

	if spec.Digest() != wantDigest || string(spec.CanonicalJSON()) != wantJSON {
		t.Fatalf("immutable spec changed after caller mutation: digest=%q json=%s", spec.Digest(), spec.CanonicalJSON())
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("Validate() error after caller mutation = %v", err)
	}
}

func TestDigestChangesWithExecutionIntent(t *testing.T) {
	base, err := New(validDocument())
	if err != nil {
		t.Fatalf("New(base) error = %v", err)
	}

	changedDocument := validDocument()
	changedDocument.Source.Ref.Revision = "sha256:" + strings.Repeat("b", 64)
	changed, err := New(changedDocument)
	if err != nil {
		t.Fatalf("New(changed) error = %v", err)
	}
	if base.Digest() == changed.Digest() {
		t.Fatalf("different source revisions produced digest %q", base.Digest())
	}
}

func TestNewRejectsInvalidContracts(t *testing.T) {
	tests := []struct {
		name string
		edit func(*model.DrillSpec)
		want string
	}{
		{name: "schema", edit: func(d *model.DrillSpec) { d.SchemaVersion = "future" }, want: "schema_version"},
		{name: "mode", edit: func(d *model.DrillSpec) { d.Mode = "future" }, want: "drill mode"},
		{name: "source revision", edit: func(d *model.DrillSpec) { d.Source.Ref.Revision = "" }, want: "source.ref.revision"},
		{name: "native provider", edit: func(d *model.DrillSpec) { d.Source.Provider = "" }, want: "source provider"},
		{name: "source driver mismatch", edit: func(d *model.DrillSpec) { d.Source.Ref.Driver = "barman" }, want: "does not match provider"},
		{name: "selection id", edit: func(d *model.DrillSpec) {
			d.BackupSelection = model.BackupSelection{Type: model.BackupSelectionByID}
		}, want: "backup_selection.backup_id"},
		{name: "target driver mismatch", edit: func(d *model.DrillSpec) { d.Target.Ref.Driver = "container" }, want: "does not match target type"},
		{name: "recovery target", edit: func(d *model.DrillSpec) {
			d.RecoveryTarget = model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "not-a-time"}
		}, want: "invalid recovery target"},
		{name: "recovery policy", edit: func(d *model.DrillSpec) {
			d.Policy.MaximumRPO = "500us"
		}, want: "invalid recovery policy"},
		{name: "empty probes", edit: func(d *model.DrillSpec) { d.ProbeProfile.Probes = nil }, want: "at least one probe"},
		{name: "too many probes", edit: func(d *model.DrillSpec) {
			d.ProbeProfile.Probes = make([]model.ProbeDescriptor, model.MaxChecksPerReport+1)
		}, want: "maximum probe count"},
		{name: "no room for required stage check", edit: func(d *model.DrillSpec) {
			d.ProbeProfile.Probes = make([]model.ProbeDescriptor, model.MaxChecksPerReport)
		}, want: "maximum probe count"},
		{name: "duplicate probe", edit: func(d *model.DrillSpec) {
			d.ProbeProfile.Probes = append(d.ProbeProfile.Probes, d.ProbeProfile.Probes[0])
		}, want: "duplicate probe name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			document := validDocument()
			tt.edit(&document)
			_, err := New(document)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSnapshotPreservesInvalidRequestForDiagnostics(t *testing.T) {
	document := validDocument()
	document.RecoveryTarget = model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "invalid"}
	spec, err := Snapshot(document)
	if err != nil {
		t.Fatalf("Snapshot() error = %v", err)
	}
	if err := spec.Validate(); err == nil || !strings.Contains(err.Error(), "invalid recovery target") {
		t.Fatalf("Validate() error = %v", err)
	}
	if !ValidDigest(spec.Digest()) {
		t.Fatalf("snapshot digest %q is invalid", spec.Digest())
	}
}

func TestParseRejectsUnknownFieldsAndTrailingValues(t *testing.T) {
	spec, err := New(validDocument())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	unknown := bytes.Replace(spec.CanonicalJSON(), []byte(`"mode":"native"`), []byte(`"mode":"native","unknown":true`), 1)
	if _, err := Parse(unknown); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Parse(unknown) error = %v", err)
	}
	if _, err := Parse(append(spec.CanonicalJSON(), []byte(` {}`)...)); err == nil || !strings.Contains(err.Error(), "multiple JSON values") {
		t.Fatalf("Parse(trailing) error = %v", err)
	}
	duplicate := bytes.Replace(
		spec.CanonicalJSON(),
		[]byte(`"mode":"native"`),
		[]byte(`"mode":"native","mode":"managed"`),
		1,
	)
	if _, err := Parse(duplicate); err == nil || !strings.Contains(err.Error(), `duplicate JSON object member "mode"`) {
		t.Fatalf("Parse(duplicate) error = %v", err)
	}
}

func validDocument() model.DrillSpec {
	return model.DrillSpec{
		Mode:    model.DrillModeNative,
		Cluster: "production-main",
		Source: model.BackupSourceSpec{
			Ref: model.ComponentRef{
				ID:       "production-main",
				Driver:   "wal-g",
				Revision: "sha256:" + strings.Repeat("a", 64),
			},
			Provider: model.ProviderWALG,
		},
		BackupSelection: model.BackupSelection{Type: model.BackupSelectionLatestAvailable},
		Target: model.RestoreTargetSpec{
			Ref: model.ComponentRef{
				ID:       "/var/tmp/pgdrill/production-main",
				Driver:   "local",
				Revision: "sha256:" + strings.Repeat("c", 64),
			},
			Spec: model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/var/tmp/pgdrill/production-main"},
		},
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		ProbeProfile: model.ProbeProfileSpec{
			Ref: model.ComponentRef{
				ID:       "production-main/inline",
				Driver:   "inline",
				Revision: "sha256:" + strings.Repeat("d", 64),
			},
			Probes: []model.ProbeDescriptor{{Type: model.ProbeSQL, Name: "select_1"}},
		},
	}
}

func TestTimestampPrecisionSurvivesSnapshotAndHistoricalRead(t *testing.T) {
	doc := validDocument()
	doc.RecoveryTarget = model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-07-20T01:02:03.123456000000+01:00"}
	spec, err := New(doc)
	if err != nil || spec.Document().RecoveryTarget.Value != "2026-07-20T00:02:03.123456Z" {
		t.Fatalf("trailing zero normalization: %v, %v", spec.Document().RecoveryTarget, err)
	}
	for _, value := range []string{"2026-07-20T00:02:03.123456789Z", "2026-07-20T03:02:03.1234567891+03:00", "2026-07-20T00:02:03.1234560001Z"} {
		doc.RecoveryTarget.Value = value
		snapshot, err := Snapshot(doc)
		if err != nil || snapshot.Document().RecoveryTarget.Value != value {
			t.Fatalf("lost original value %s: %v", value, err)
		}
		if _, err := New(doc); err == nil {
			t.Fatalf("New accepted %s", value)
		}
		if _, err := Parse(snapshot.CanonicalJSON()); err == nil {
			t.Fatalf("Parse accepted %s", value)
		}
		if value == "2026-07-20T00:02:03.1234560001Z" {
			// The original writer truncated this input to whole microseconds.
			historical, err := ParseHistorical(snapshot.CanonicalJSON())
			if err != nil || historical.Digest() != spec.Digest() {
				t.Fatalf("historical truncation: %v", err)
			}
			continue
		}
		historical, err := ParseHistorical(snapshot.CanonicalJSON())
		if err != nil || historical.Document().RecoveryTarget.Value != "2026-07-20T00:02:03.123456789Z" {
			t.Fatalf("historical normalization mismatch for %s: %v", value, err)
		}
		if err := historical.Validate(); err == nil {
			t.Fatalf("historical spec admitted to execution: %s", value)
		}
	}
}
