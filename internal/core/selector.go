package core

import (
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
)

type LatestAvailableSelector = catalog.LatestAvailableSelector

func SelectBackup(s model.BackupSelection, c model.BackupCatalog, t model.RecoveryTarget) (model.Backup, error) {
	return catalog.SelectBackup(s, c, t)
}
