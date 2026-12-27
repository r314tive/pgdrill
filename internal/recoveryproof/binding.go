package recoveryproof

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
)

func observationArgs(connection, query string) []string {
	return []string{"-X", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-d", connection, "-c", query}
}

// Observe identity and recovery in one query on one connection.
func SystemObservationArgs(connection string) []string {
	return observationArgs(connection, observationPrefix+`'system_identifier', (SELECT system_identifier::text FROM pg_catalog.pg_control_system()),
  'data_directory', pg_catalog.current_setting('data_directory'),
  'port', pg_catalog.inet_server_port()::text,
  `+observationFields)
}

// ValidateWALGBinding runs before user probes and on every successful v4 read.
func ValidateWALGBinding(r model.DrillResult) error {
	var launch map[string]string
	var fetch, sql *model.CommandEvidence
	var observationID string
	for _, c := range r.Checks {
		if c.Name == CheckName && len(c.EvidenceIDs) == 1 {
			observationID = c.EvidenceIDs[0]
		}
	}
	for _, e := range r.Evidence {
		cmd := e.Command
		if e.ID == observationID {
			sql = cmd
		}
		switch e.Attributes[model.ProofRoleAttribute] {
		case model.ProofRolePostgresStart:
			if launch != nil {
				return fmt.Errorf("ambiguous PostgreSQL launch")
			}
			launch = e.Attributes
		case model.ProofRoleCatalogValidation:
			if cmd == nil || catalog.ValidateRepository(r, cmd.Env) != nil {
				return fmt.Errorf("WAL-G verification repository differs from discovery")
			}
		case model.ProofRoleRestoreExecution:
			if cmd != nil && len(cmd.Args) > 0 && cmd.Args[0] == "backup-fetch" {
				if fetch != nil {
					return fmt.Errorf("ambiguous WAL-G backup-fetch")
				}
				fetch = cmd
			}
		}
	}
	if fetch == nil || len(fetch.Args) != 3 || fetch.Args[1] == "" || fetch.Args[1] != launch["data_directory"] || fetch.Args[2] != r.Backup.ProviderID {
		return fmt.Errorf("WAL-G backup-fetch does not match PostgreSQL launch")
	}
	// Report readers can run on a different OS from the Unix restore host.
	expected := path.Join(r.Target.WorkDir, "data")
	if !path.IsAbs(r.Target.WorkDir) && strings.Contains(r.Target.WorkDir, "\\") {
		expected = strings.TrimSuffix(r.Target.WorkDir, "\\") + "\\data"
	}
	if fetch.Args[1] != expected {
		return fmt.Errorf("backup-fetch destination differs from the selected target")
	}
	if launch["archive_digest"] == "" || launch["archive_digest"] != r.Spec.Source.ArchiveDigest {
		return fmt.Errorf("PostgreSQL launch archive differs from selected repository")
	}
	if launch["object_inventory_digest"] != r.Spec.Source.ObjectInventoryDigest {
		return fmt.Errorf("PostgreSQL object inventory mismatch")
	}
	if launch[catalog.ContentDigestAttribute] != r.Spec.Source.ArchiveContentDigest {
		return fmt.Errorf("PostgreSQL archive content observation differs from specification")
	}
	if err := catalog.ValidateCommands(r, r.Evidence); err != nil {
		return err
	}
	if sql == nil || len(sql.Args) != 9 || !slices.Equal(sql.Args, SystemObservationArgs(sql.Args[6])) {
		return fmt.Errorf("system_identifier requires the PostgreSQL identity query")
	}
	obs, err := ParseObservation([]byte(sql.Stdout))
	if err != nil || obs.SystemIdentifier == "" || obs.SystemIdentifier != r.Backup.SystemIdentifier {
		return fmt.Errorf("restored PostgreSQL system_identifier does not match selected WAL-G backup")
	}
	port, err := strconv.ParseUint(obs.Port, 10, 16)
	if err != nil || port == 0 || strconv.FormatUint(port, 10) != obs.Port {
		return fmt.Errorf("invalid PostgreSQL observation port")
	}
	if obs.DataDirectory != launch["data_directory"] || obs.Port == "" || obs.Port != launch["port"] {
		return fmt.Errorf("SQL observation does not match PostgreSQL launch directory and port")
	}
	return nil
}
