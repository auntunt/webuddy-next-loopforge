package repo

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openPlatformStateDB(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenTestFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func checkPlatformState(t *testing.T, r *PlatformStateRepo, ns, want string) {
	t.Helper()
	raw, found, err := r.Load(ns)
	if err != nil || found != (want != "") || string(raw) != want || (!found && raw != nil) {
		t.Fatalf("Load(%q) = %q, %v, %v, want %q", ns, raw, found, err, want)
	}
}

func TestADEPlatformStateSaveAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.db")
	s := openPlatformStateDB(t, path)
	r := s.PlatformState
	ns := strings.Repeat("x", 191)
	checkPlatformState(t, r, ns, "")
	if err := r.Save(ns, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	checkPlatformState(t, r, ns, "{}")
	// Use a fixed past timestamp so the assertion doesn't rely on clock resolution.
	past := time.Unix(100, 0).UTC()
	if err := s.DB.Model(&adePlatformStateRow{Namespace: ns}).UpdateColumns(map[string]any{
		"created_at": past, "updated_at": past,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.Save(ns, []byte("[]")); err != nil {
		t.Fatal(err)
	}
	var row adePlatformStateRow
	if err := s.DB.First(&row, "namespace = ?", ns).Error; err != nil {
		t.Fatal(err)
	}
	if !row.CreatedAt.Equal(past) || !row.UpdatedAt.After(past) {
		t.Fatalf("wrong upsert timestamps: %+v", row)
	}
	s.Close()
	checkPlatformState(t, openPlatformStateDB(t, path).PlatformState, ns, "[]")
}

func TestADEPlatformStateMutateAndValidation(t *testing.T) {
	r := openPlatformStateDB(t, filepath.Join(t.TempDir(), "platform.db")).PlatformState
	for _, ns := range []string{"", " \t\n", strings.Repeat("x", 192)} {
		if _, _, err := r.Load(ns); err == nil {
			t.Errorf("Load accepted %q", ns)
		}
		if err := r.Save(ns, []byte("{}")); err == nil {
			t.Errorf("Save accepted %q", ns)
		}
		if _, err := r.Mutate(ns, func([]byte, bool) ([]byte, error) {
			t.Fatal("callback called for invalid namespace")
			return nil, nil
		}); err == nil {
			t.Errorf("Mutate accepted %q", ns)
		}
	}
	input := []byte("{}")
	out, err := r.Mutate("test", func(raw []byte, found bool) ([]byte, error) {
		if found || raw != nil {
			t.Fatalf("first mutation got %q, %v", raw, found)
		}
		return input, nil
	})
	input[0] = '!'
	if err != nil || string(out) != "{}" {
		t.Fatalf("first mutation = %q, %v", out, err)
	}
	stop := errors.New("abort")
	for _, ns := range []string{"test", "missing"} {
		if err := r.Save(ns, []byte("{")); err == nil {
			t.Fatal("invalid JSON saved")
		}
		if _, err := r.Mutate(ns, func([]byte, bool) ([]byte, error) { return []byte("["), nil }); err == nil {
			t.Fatal("invalid mutation saved")
		}
		if _, err := r.Mutate(ns, func(raw []byte, found bool) ([]byte, error) {
			if found != (ns == "test") || (found && string(raw) != "{}") {
				t.Fatalf("mutation got %q, %v for %s", raw, found, ns)
			}
			return []byte("[]"), stop
		}); !errors.Is(err, stop) {
			t.Fatalf("callback error = %v", err)
		}
	}
	checkPlatformState(t, r, "test", "{}")
	checkPlatformState(t, r, "missing", "")
}

func TestADEPlatformStateConcurrentMutate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.db")
	repos := []*PlatformStateRepo{
		openPlatformStateDB(t, path).PlatformState,
		openPlatformStateDB(t, path).PlatformState,
	}
	const workers = 32
	var first atomic.Int32
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			_, err := repos[i%len(repos)].Mutate("count", func(raw []byte, found bool) ([]byte, error) {
				if !found {
					first.Add(1)
					return []byte("1"), nil
				}
				n, err := strconv.Atoi(string(raw))
				return []byte(strconv.Itoa(n + 1)), err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if first.Load() != 1 {
		t.Fatalf("saw %d first inserts", first.Load())
	}
	checkPlatformState(t, repos[0], "count", strconv.Itoa(workers))
}
