package repo

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

type TasteRepo struct {
	*deps
}

type TasteAtomFilter struct {
	TenantID          string
	UserID            int64
	ProjectID         string
	Dimension         string
	Status            string
	SourceWorkItemID  string
	SourceCandidateID string
}

func tasteAtomFromRow(row tasteAtomRow) (domain.TasteAtom, error) {
	if len(bytes.TrimSpace(row.Payload)) == 0 {
		return domain.TasteAtom{}, fmt.Errorf("decode taste atom %s: empty payload", row.ID)
	}
	var a domain.TasteAtom
	if err := json.Unmarshal(row.Payload, &a); err != nil {
		return domain.TasteAtom{}, fmt.Errorf("decode taste atom %s: %w", row.ID, err)
	}
	a.ID = row.ID
	a.TenantID = row.TenantID
	a.UserID = row.UserID
	a.ProjectID = row.ProjectID
	a.Dimension = row.Dimension
	a.Status = row.Status
	a.SharedKBID = row.SharedKBID
	a.SourceWorkItemID = row.SourceWorkItemID
	a.SourceCandidateID = row.SourceCandidateID
	if row.Created != nil {
		a.CreatedAt = row.Created.UTC()
	}
	if row.Updated != nil {
		a.UpdatedAt = row.Updated.UTC()
	}
	return a, nil
}

// TasteRuleID derives an injective RuleDefinition ID from the full TasteAtom ID
// without stripping prefixes, preventing collisions between distinct atom IDs.
func TasteRuleID(atomID string) string {
	id := strings.TrimSpace(atomID)
	if id == "" {
		return ""
	}
	return "rule_taste_atom_" + id
}

// TasteAtomDeterministicID returns the stable deterministic ID for a TasteAtom tuple.
func TasteAtomDeterministicID(tenantID, projectID, dimension, rule string) string {
	return tasteAtomDeterministicID(tenantID, projectID, dimension, rule)
}

func tasteAtomDeterministicID(tenantID, projectID, dimension, rule string) string {
	key := strings.ToLower(strings.TrimSpace(tenantID)) + "|" +
		strings.ToLower(strings.TrimSpace(projectID)) + "|" +
		strings.ToLower(strings.TrimSpace(dimension)) + "|" +
		strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(rule)), " "))
	sum := sha1.Sum([]byte(key))
	return "ta_" + hex.EncodeToString(sum[:10])
}

func (r *TasteRepo) UpsertTasteAtom(atom domain.TasteAtom) (domain.TasteAtom, error) {
	if strings.TrimSpace(atom.TenantID) == "" {
		atom.TenantID = "default"
	}
	if strings.TrimSpace(atom.Dimension) == "" {
		atom.Dimension = "workflow"
	}
	if strings.TrimSpace(atom.Status) == "" {
		atom.Status = "candidate"
	}
	if strings.TrimSpace(atom.SourceTool) == "" {
		atom.SourceTool = "manual"
	}
	if atom.Frequency <= 0 {
		atom.Frequency = 1
	}
	if atom.Confidence <= 0 {
		atom.Confidence = 0.75
	}
	if strings.TrimSpace(atom.ID) == "" {
		atom.ID = tasteAtomDeterministicID(atom.TenantID, atom.ProjectID, atom.Dimension, atom.Rule)
	}

	var saved domain.TasteAtom
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var existing tasteAtomRow
		err := td.locking(tx.Where("id = ?", atom.ID)).Take(&existing).Error
		now := time.Now().UTC()
		if err == nil {
			prev, perr := tasteAtomFromRow(existing)
			if perr != nil {
				return perr
			}
			if strings.TrimSpace(prev.TenantID) != "" && strings.TrimSpace(atom.TenantID) != "" && strings.TrimSpace(prev.TenantID) != strings.TrimSpace(atom.TenantID) {
				return fmt.Errorf("taste_scope_conflict: cannot change tenant of taste atom %s from %s to %s", atom.ID, prev.TenantID, atom.TenantID)
			}
			if strings.TrimSpace(prev.ProjectID) != "" && strings.TrimSpace(atom.ProjectID) != "" && strings.TrimSpace(prev.ProjectID) != strings.TrimSpace(atom.ProjectID) {
				return fmt.Errorf("taste_scope_conflict: cannot change project of taste atom %s from %s to %s", atom.ID, prev.ProjectID, atom.ProjectID)
			}
			atom.TenantID = prev.TenantID
			atom.ProjectID = prev.ProjectID
			if prev.UserID > 0 {
				atom.UserID = prev.UserID
			}
			if prev.Status == "published" && atom.Status == "candidate" {
				// Preserve the entire published atom verbatim; only bump frequency and updatedAt.
				nextFreq := prev.Frequency + 1
				if atom.Frequency > prev.Frequency {
					nextFreq = atom.Frequency
				}
				atom = prev
				atom.Frequency = nextFreq
				atom.UpdatedAt = now
			} else {
				if prev.Status == "published" && atom.Status != "published" {
					return fmt.Errorf("cannot transition published taste atom %s to %s via UpsertTasteAtom; use coordinated revocation", atom.ID, atom.Status)
				}
				if atom.Title == "" {
					atom.Title = prev.Title
				}
				if atom.Rule == "" {
					atom.Rule = prev.Rule
				}
				if atom.Rationale == "" {
					atom.Rationale = prev.Rationale
				}
				if atom.EvidenceQuote == "" {
					atom.EvidenceQuote = prev.EvidenceQuote
				}
				if atom.SharedKBID == "" {
					atom.SharedKBID = prev.SharedKBID
				}
				if atom.RuleID == "" {
					atom.RuleID = prev.RuleID
				}
				if atom.SourceWorkItemID == "" {
					atom.SourceWorkItemID = prev.SourceWorkItemID
				}
				if atom.SourceCandidateID == "" {
					atom.SourceCandidateID = prev.SourceCandidateID
				}
				if prev.Frequency >= atom.Frequency {
					atom.Frequency = prev.Frequency + 1
				}
				atom.CreatedAt = prev.CreatedAt
				atom.UpdatedAt = now
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		} else {
			if atom.CreatedAt.IsZero() {
				atom.CreatedAt = now
			}
			atom.UpdatedAt = now
		}
		cr := atom.CreatedAt.UTC()
		up := atom.UpdatedAt.UTC()
		row := tasteAtomRow{
			ID:                atom.ID,
			TenantID:          strings.TrimSpace(atom.TenantID),
			UserID:            atom.UserID,
			ProjectID:         strings.TrimSpace(atom.ProjectID),
			Dimension:         strings.TrimSpace(atom.Dimension),
			Status:            strings.TrimSpace(atom.Status),
			SharedKBID:        strings.TrimSpace(atom.SharedKBID),
			SourceWorkItemID:  strings.TrimSpace(atom.SourceWorkItemID),
			SourceCandidateID: strings.TrimSpace(atom.SourceCandidateID),
			Payload:           mustJSON(atom),
			Created:           &cr,
			Updated:           &up,
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		var derr error
		saved, derr = tasteAtomFromRow(row)
		return derr
	})
	return saved, err
}

// PublishTasteAtomAndRuleTx atomically persists the promoted RuleDefinition (or deletes
// any stale rule_taste_<id> when rule is nil) and marks the TasteAtom published inside one DB transaction.
func (r *TasteRepo) PublishTasteAtomAndRuleTx(atom domain.TasteAtom, rule *domain.RuleDefinition) (domain.TasteAtom, error) {
	if strings.TrimSpace(atom.ID) == "" {
		return domain.TasteAtom{}, errors.New("taste atom id is required")
	}
	var saved domain.TasteAtom
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var existing tasteAtomRow
		err := td.locking(tx.Where("id = ?", strings.TrimSpace(atom.ID))).Take(&existing).Error
		now := time.Now().UTC()
		prevRuleID := ""
		if err == nil {
			prev, perr := tasteAtomFromRow(existing)
			if perr != nil {
				return perr
			}
			if strings.TrimSpace(prev.TenantID) != "" && strings.TrimSpace(atom.TenantID) != "" && strings.TrimSpace(prev.TenantID) != strings.TrimSpace(atom.TenantID) {
				return fmt.Errorf("taste_scope_conflict: cannot change tenant of taste atom %s from %s to %s", atom.ID, prev.TenantID, atom.TenantID)
			}
			if strings.TrimSpace(prev.ProjectID) != "" && strings.TrimSpace(atom.ProjectID) != "" && strings.TrimSpace(prev.ProjectID) != strings.TrimSpace(atom.ProjectID) {
				return fmt.Errorf("taste_scope_conflict: cannot change project of taste atom %s from %s to %s", atom.ID, prev.ProjectID, atom.ProjectID)
			}
			atom.TenantID = prev.TenantID
			atom.ProjectID = prev.ProjectID
			if prev.UserID > 0 {
				atom.UserID = prev.UserID
			}
			prevRuleID = strings.TrimSpace(prev.RuleID)
			if atom.Title == "" {
				atom.Title = prev.Title
			}
			if atom.Rule == "" {
				atom.Rule = prev.Rule
			}
			if atom.Rationale == "" {
				atom.Rationale = prev.Rationale
			}
			if atom.EvidenceQuote == "" {
				atom.EvidenceQuote = prev.EvidenceQuote
			}
			if atom.SourceWorkItemID == "" {
				atom.SourceWorkItemID = prev.SourceWorkItemID
			}
			if atom.SourceCandidateID == "" {
				atom.SourceCandidateID = prev.SourceCandidateID
			}
			if prev.Frequency >= atom.Frequency {
				atom.Frequency = prev.Frequency + 1
			}
			atom.CreatedAt = prev.CreatedAt
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if rule != nil {
			rule.UpdatedAt = now
			if err := upsert(tx, "rules", map[string]any{
				"id": rule.ID, "name": rule.Name, "payload": mustJSON(*rule), "updated_at": timePtr(rule.UpdatedAt),
			}); err != nil {
				return err
			}
			atom.RuleID = strings.TrimSpace(rule.ID)
		} else {
			derivedRuleID := TasteRuleID(atom.ID)
			for _, rid := range []string{prevRuleID, strings.TrimSpace(atom.RuleID), derivedRuleID} {
				if rid != "" {
					if err := tx.Table("rules").Where("id = ?", rid).Delete(nil).Error; err != nil {
						return fmt.Errorf("delete stale rule %s: %w", rid, err)
					}
				}
			}
			atom.RuleID = ""
		}
		if atom.TenantID == "" {
			atom.TenantID = "default"
		}
		if atom.Dimension == "" {
			atom.Dimension = "workflow"
		}
		if atom.SourceTool == "" {
			atom.SourceTool = "manual"
		}
		if atom.Frequency <= 0 {
			atom.Frequency = 1
		}
		if atom.Confidence <= 0 {
			atom.Confidence = 0.75
		}
		if atom.CreatedAt.IsZero() {
			atom.CreatedAt = now
		}
		atom.Status = "published"
		atom.UpdatedAt = now
		cr := atom.CreatedAt.UTC()
		up := atom.UpdatedAt.UTC()
		row := tasteAtomRow{
			ID:                strings.TrimSpace(atom.ID),
			TenantID:          strings.TrimSpace(atom.TenantID),
			UserID:            atom.UserID,
			ProjectID:         strings.TrimSpace(atom.ProjectID),
			Dimension:         strings.TrimSpace(atom.Dimension),
			Status:            "published",
			SharedKBID:        strings.TrimSpace(atom.SharedKBID),
			SourceWorkItemID:  strings.TrimSpace(atom.SourceWorkItemID),
			SourceCandidateID: strings.TrimSpace(atom.SourceCandidateID),
			Payload:           mustJSON(atom),
			Created:           &cr,
			Updated:           &up,
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		var derr error
		saved, derr = tasteAtomFromRow(row)
		return derr
	})
	return saved, err
}

// ArchiveTasteAtomAndDeleteRulesTx atomically deletes linked execution rules (idempotently)
// and persists the TasteAtom with status="archived" inside a single DB transaction.
func (r *TasteRepo) ArchiveTasteAtomAndDeleteRulesTx(atom domain.TasteAtom, ruleIDs ...string) (domain.TasteAtom, error) {
	if strings.TrimSpace(atom.ID) == "" {
		return domain.TasteAtom{}, errors.New("taste atom id is required")
	}
	var saved domain.TasteAtom
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var existing tasteAtomRow
		err := td.locking(tx.Where("id = ?", strings.TrimSpace(atom.ID))).Take(&existing).Error
		now := time.Now().UTC()
		prevRuleID := ""
		if err == nil {
			prev, perr := tasteAtomFromRow(existing)
			if perr != nil {
				return perr
			}
			if strings.TrimSpace(prev.TenantID) != "" && strings.TrimSpace(atom.TenantID) != "" && strings.TrimSpace(prev.TenantID) != strings.TrimSpace(atom.TenantID) {
				return fmt.Errorf("taste_scope_conflict: cannot change tenant of taste atom %s from %s to %s", atom.ID, prev.TenantID, atom.TenantID)
			}
			if strings.TrimSpace(prev.ProjectID) != "" && strings.TrimSpace(atom.ProjectID) != "" && strings.TrimSpace(prev.ProjectID) != strings.TrimSpace(atom.ProjectID) {
				return fmt.Errorf("taste_scope_conflict: cannot change project of taste atom %s from %s to %s", atom.ID, prev.ProjectID, atom.ProjectID)
			}
			atom.TenantID = prev.TenantID
			atom.ProjectID = prev.ProjectID
			if prev.UserID > 0 {
				atom.UserID = prev.UserID
			}
			prevRuleID = strings.TrimSpace(prev.RuleID)
			if atom.TenantID == "" {
				atom.TenantID = prev.TenantID
			}
			if atom.Dimension == "" {
				atom.Dimension = prev.Dimension
			}
			if atom.Title == "" {
				atom.Title = prev.Title
			}
			if atom.Rule == "" {
				atom.Rule = prev.Rule
			}
			if atom.Rationale == "" {
				atom.Rationale = prev.Rationale
			}
			if atom.EvidenceQuote == "" {
				atom.EvidenceQuote = prev.EvidenceQuote
			}
			if atom.SourceTool == "" {
				atom.SourceTool = prev.SourceTool
			}
			if atom.SharedKBID == "" {
				atom.SharedKBID = prev.SharedKBID
			}
			if atom.RuleID == "" {
				atom.RuleID = prev.RuleID
			}
			if atom.CreatedAt.IsZero() {
				atom.CreatedAt = prev.CreatedAt
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		allRuleIDs := append([]string(nil), ruleIDs...)
		if prevRuleID != "" {
			allRuleIDs = append(allRuleIDs, prevRuleID)
		}
		for _, rid := range allRuleIDs {
			clean := strings.TrimSpace(rid)
			if clean == "" {
				continue
			}
			if err := tx.Table("rules").Where("id = ?", clean).Delete(nil).Error; err != nil {
				return fmt.Errorf("delete rule %s: %w", clean, err)
			}
		}
		if atom.TenantID == "" {
			atom.TenantID = "default"
		}
		if atom.Dimension == "" {
			atom.Dimension = "workflow"
		}
		if atom.SourceTool == "" {
			atom.SourceTool = "manual"
		}
		if atom.CreatedAt.IsZero() {
			atom.CreatedAt = now
		}
		atom.Status = "archived"
		atom.UpdatedAt = now
		cr := atom.CreatedAt.UTC()
		up := atom.UpdatedAt.UTC()
		row := tasteAtomRow{
			ID:                strings.TrimSpace(atom.ID),
			TenantID:          strings.TrimSpace(atom.TenantID),
			UserID:            atom.UserID,
			ProjectID:         strings.TrimSpace(atom.ProjectID),
			Dimension:         strings.TrimSpace(atom.Dimension),
			Status:            "archived",
			SharedKBID:        strings.TrimSpace(atom.SharedKBID),
			SourceWorkItemID:  strings.TrimSpace(atom.SourceWorkItemID),
			SourceCandidateID: strings.TrimSpace(atom.SourceCandidateID),
			Payload:           mustJSON(atom),
			Created:           &cr,
			Updated:           &up,
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		var derr error
		saved, derr = tasteAtomFromRow(row)
		return derr
	})
	return saved, err
}

func (r *TasteRepo) GetTasteAtom(id string) (domain.TasteAtom, bool, error) {
	var row tasteAtomRow
	err := r.DB.Where("id = ?", strings.TrimSpace(id)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.TasteAtom{}, false, nil
	}
	if err != nil {
		return domain.TasteAtom{}, false, err
	}
	a, derr := tasteAtomFromRow(row)
	if derr != nil {
		return domain.TasteAtom{}, false, derr
	}
	return a, true, nil
}

func (r *TasteRepo) ListTasteAtoms(f TasteAtomFilter) ([]domain.TasteAtom, error) {
	q := r.DB.Model(&tasteAtomRow{})
	if t := strings.TrimSpace(f.TenantID); t != "" {
		q = q.Where("tenant_id = ?", t)
	}
	if f.UserID > 0 {
		q = q.Where("user_id = ? OR user_id = 0", f.UserID)
	}
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		q = q.Where("project_id = ? OR project_id = ''", pid)
	}
	if dim := strings.TrimSpace(f.Dimension); dim != "" {
		q = q.Where("dimension = ?", dim)
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		q = q.Where("status = ?", st)
	}
	if wi := strings.TrimSpace(f.SourceWorkItemID); wi != "" {
		q = q.Where("source_work_item_id = ?", wi)
	}
	if cand := strings.TrimSpace(f.SourceCandidateID); cand != "" {
		q = q.Where("source_candidate_id = ?", cand)
	}
	var rows []tasteAtomRow
	if err := q.Order("updated_at DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.TasteAtom, 0, len(rows))
	for _, row := range rows {
		a, derr := tasteAtomFromRow(row)
		if derr != nil {
			return nil, derr
		}
		out = append(out, a)
	}
	return out, nil
}

func (r *TasteRepo) DeleteTasteAtom(id string) error {
	return r.DB.Where("id = ?", strings.TrimSpace(id)).Delete(&tasteAtomRow{}).Error
}
