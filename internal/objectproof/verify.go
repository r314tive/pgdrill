package objectproof

import (
	"encoding/json"
	"fmt"

	"github.com/r314tive/pgdrill/internal/evidence/objectreads"
	"github.com/r314tive/pgdrill/internal/model"
)

// Match compares every delivered object, including metadata and repeated
// reads, with the original independently supplied inventory.
func Match(r model.DrillResult, file string) error {
	inv, id, err := loadInventory(file)
	if err != nil {
		return err
	}
	if r.Status != model.DrillStatusPassed || r.Spec == nil || r.Spec.Source.ObjectInventoryDigest != id {
		return fmt.Errorf("expected a passed report bound to this inventory")
	}
	if err := objectreads.Validate(r); err != nil {
		return err
	}
	return matchInventory(r, inv)
}

func matchInventory(r model.DrillResult, inv Inventory) error {
	for _, e := range r.Evidence {
		if e.Attributes[model.ProofRoleAttribute] == model.ProofRoleBackupDiscovery && (e.Command == nil || e.Command.Env["WALG_S3_PREFIX"] != "s3://"+inv.Bucket+"/"+inv.Prefix) {
			return fmt.Errorf("inventory repository mismatch")
		}
	}
	byKey := make(map[string]*Object, len(inv.Objects))
	for i := range inv.Objects {
		o := &inv.Objects[i]
		byKey[o.Key] = o
	}
	for _, x := range r.ObjectReads {
		o := byKey[x.Key]
		if o == nil || o.VersionID != x.VersionID || o.Size != x.Size || o.SHA256 != x.SHA256 {
			return fmt.Errorf("object read differs from inventory")
		}
	}
	return nil
}

func Receipt(r model.DrillResult, reportDigest string) ([]byte, error) {
	return json.Marshal(struct {
		Schema    string             `json:"schema_version"`
		Report    string             `json:"report_digest"`
		Run       string             `json:"run_id"`
		Attempt   string             `json:"attempt_id"`
		Inventory string             `json:"inventory_digest"`
		Reads     []model.ObjectRead `json:"reads"`
	}{"pgdrill.object-receipt/v1", reportDigest, r.ID, r.AttemptID, r.Spec.Source.ObjectInventoryDigest, r.ObjectReads})
}
