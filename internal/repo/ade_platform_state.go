package repo

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type adePlatformStateRow struct {
	Namespace string `gorm:"primaryKey;size:191"`
	Payload   string `gorm:"type:longtext;not null"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (adePlatformStateRow) TableName() string { return "ade_platform_states" }

type PlatformStateRepo struct {
	*deps
	closeMu     sync.Mutex
	onTestClose func()
}

// SetTestCloseHook registers a callback invoked once when an ephemeral test
// Store (OpenTest / OpenTestFile) closes. Production stores never invoke it so
// late shutdown reads remain bound and fail closed.
func (r *PlatformStateRepo) SetTestCloseHook(fn func()) {
	if r == nil {
		return
	}
	r.closeMu.Lock()
	r.onTestClose = fn
	r.closeMu.Unlock()
}

func (r *PlatformStateRepo) notifyTestClose() {
	if r == nil {
		return
	}
	r.closeMu.Lock()
	fn := r.onTestClose
	r.onTestClose = nil
	r.closeMu.Unlock()
	if fn != nil {
		fn()
	}
}

func validatePlatformNamespace(namespace string) error {
	if strings.TrimSpace(namespace) == "" || len(namespace) > 191 {
		return errors.New("invalid ADE platform state namespace")
	}
	return nil
}

var errInvalidPlatformJSON = errors.New("invalid ADE platform state JSON")

// WithTx keeps platform access checks on the connection held by the caller.
func (r *PlatformStateRepo) WithTx(tx *gorm.DB) *PlatformStateRepo {
	return &PlatformStateRepo{deps: &deps{DB: tx}}
}

func (r *PlatformStateRepo) Load(namespace string) ([]byte, bool, error) {
	if err := validatePlatformNamespace(namespace); err != nil {
		return nil, false, err
	}
	var row adePlatformStateRow
	err := r.DB.First(&row, "namespace = ?", namespace).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(row.Payload), true, nil
}

// TakeoverManifestForCandidate also covers long, hashed namespace keys.
func (r *PlatformStateRepo) TakeoverManifestForCandidate(candidateID string) ([]byte, bool, error) {
	var row adePlatformStateRow
	err := r.DB.Where("namespace LIKE ? ESCAPE '!'", "takeover!_manifest:%").
		Where(r.sqlJSONText("$.manifest.candidateId")+" = ?", "$.manifest.candidateId", candidateID).
		Order("updated_at DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(row.Payload), true, nil
}

func (r *PlatformStateRepo) Save(namespace string, payload []byte) error {
	if err := validatePlatformNamespace(namespace); err != nil {
		return err
	}
	if !json.Valid(payload) {
		return errInvalidPlatformJSON
	}
	return r.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "namespace"}},
		DoUpdates: clause.AssignmentColumns([]string{"payload", "updated_at"}),
	}).Create(&adePlatformStateRow{Namespace: namespace, Payload: string(payload)}).Error
}

// Mutate serializes modifications of one namespace. A concurrent first insert
// or an InnoDB gap-lock deadlock can cause fn to run again.
func (r *PlatformStateRepo) Mutate(namespace string, fn func([]byte, bool) ([]byte, error)) ([]byte, error) {
	if err := validatePlatformNamespace(namespace); err != nil {
		return nil, err
	}
	var result []byte
	err := RetryDeadlock(func() error {
		return r.DB.Transaction(func(tx *gorm.DB) error {
			var row adePlatformStateRow
			for attempt := range 2 {
				err := r.locking(tx).First(&row, "namespace = ?", namespace).Error
				found := err == nil
				if !found && (attempt > 0 || !errors.Is(err, gorm.ErrRecordNotFound)) {
					return err
				}
				var existing []byte
				if found {
					existing = []byte(row.Payload)
				}
				next, err := fn(existing, found)
				if err != nil {
					return err
				}
				if !json.Valid(next) {
					return errInvalidPlatformJSON
				}
				result = bytes.Clone(next)
				if found {
					return tx.Model(&row).Update("payload", string(next)).Error
				}
				created, err := r.insertIfMissing(tx, &adePlatformStateRow{Namespace: namespace, Payload: string(next)})
				if err != nil || created {
					return err
				}
				// A competing writer won. Retry against its locked value.
			}
			return gorm.ErrRecordNotFound
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (r *PlatformStateRepo) insertIfMissing(tx *gorm.DB, row *adePlatformStateRow) (bool, error) {
	if r.isMySQL() {
		// MySQL implements DoNothing as a no-op UPDATE. With clientFoundRows
		// that reports one affected row even on conflict. Use the duplicate
		// key error translated by Open instead.
		err := tx.Create(row).Error
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return false, nil
		}
		return err == nil, err
	}
	insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
	return insert.RowsAffected > 0, insert.Error
}
