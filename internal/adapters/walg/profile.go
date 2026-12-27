package walg

import (
	"fmt"
	"strings"
)

type WALVerifyScope string

const (
	WALVerifyScopeSelectedBackup WALVerifyScope = "selected_backup"
	WALVerifyScopeCurrentCluster WALVerifyScope = "current_cluster"
)

func (s WALVerifyScope) Normalized() WALVerifyScope {
	if strings.TrimSpace(string(s)) == "" {
		return WALVerifyScopeSelectedBackup
	}
	return WALVerifyScope(strings.TrimSpace(string(s)))
}

func (s WALVerifyScope) Validate() error {
	switch s.Normalized() {
	case WALVerifyScopeSelectedBackup, WALVerifyScopeCurrentCluster:
		return nil
	default:
		return fmt.Errorf("unsupported wal-g wal-verify scope %q", s)
	}
}
