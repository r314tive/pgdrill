package walg

import "testing"

func TestWALVerifyScopeNormalizationAndValidation(t *testing.T) {
	tests := []struct {
		name    string
		scope   WALVerifyScope
		want    WALVerifyScope
		wantErr bool
	}{
		{name: "default", want: WALVerifyScopeSelectedBackup},
		{name: "selected backup", scope: WALVerifyScopeSelectedBackup, want: WALVerifyScopeSelectedBackup},
		{name: "trimmed current cluster", scope: " current_cluster ", want: WALVerifyScopeCurrentCluster},
		{name: "unknown", scope: "future", want: "future", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.scope.Normalized(); got != test.want {
				t.Fatalf("Normalized() = %q, want %q", got, test.want)
			}
			if err := test.scope.Validate(); (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestCurrentClusterScopeRejectsSelectedBackupInputs(t *testing.T) {
	for _, config := range []WALVerifyConfig{
		{Scope: WALVerifyScopeCurrentCluster, BackupName: "base_1"},
		{Scope: WALVerifyScopeCurrentCluster, LSN: "0/1"},
		{Scope: WALVerifyScopeCurrentCluster, Timeline: "1"},
	} {
		if err := config.Validate(); err == nil {
			t.Fatalf("Validate() accepted selected-backup input: %#v", config)
		}
	}
}
