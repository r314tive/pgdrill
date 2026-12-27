package catalog

import (
	"fmt"

	"github.com/r314tive/pgdrill/internal/model"
)

const ContentDigestAttribute = "archive_content_digest"

// ContentRoot defines the only WAL-G profile for which an archive-tree/v1
// observation is meaningful. Apply it both to live and retained environments.
func ContentRoot(env map[string]string) (string, error) {
	repo, err := WALGRepository(env)
	if err != nil {
		return "", err
	}
	root := repo["WALG_FILE_PREFIX"]
	if root == "" {
		root = repo["WALE_FILE_PREFIX"]
	}
	if root == "" {
		return "", fmt.Errorf("archive content verification requires WAL-G FILE storage")
	}
	if _, ok := env["WALG_PREFETCH_DIR"]; ok || env["WALG_DOWNLOAD_CONCURRENCY"] != "1" {
		return "", fmt.Errorf("archive content verification requires private WAL prefetch and WALG_DOWNLOAD_CONCURRENCY=1")
	}
	return root, nil
}

func validateContent(r model.DrillResult, e model.EvidenceRecord) error {
	observed, present := e.Attributes[ContentDigestAttribute]
	if r.Spec == nil || r.Spec.Source.ArchiveContentDigest == "" {
		if present {
			return fmt.Errorf("unexpected WAL-G archive content observation")
		}
		return nil
	}
	if r.SchemaVersion != model.CurrentReportSchemaVersion || !model.IsSHA256Digest(observed) || observed != r.Spec.Source.ArchiveContentDigest {
		return fmt.Errorf("WAL-G archive content observation differs from specification")
	}
	_, err := ContentRoot(e.Command.Env)
	return err
}
