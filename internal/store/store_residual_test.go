package store

import (
	"testing"
	"time"
)

func TestEnsureUserPreservesUsernameWhenEmpty(t *testing.T) {
	st, err := Open(t.TempDir() + "/ensure-user.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	u, err := st.EnsureUser(1, "alice", now)
	if err != nil || u.Username != "alice" {
		t.Fatalf("EnsureUser #1: %+v err=%v", u, err)
	}
	u, err = st.EnsureUser(1, "", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("EnsureUser #2: %v", err)
	}
	if u.Username != "alice" {
		t.Fatalf("пустой username затёр сохранённый: %q", u.Username)
	}
	u, err = st.EnsureUser(1, "alice2", now.Add(2*time.Minute))
	if err != nil || u.Username != "alice2" {
		t.Fatalf("EnsureUser #3: %+v err=%v", u, err)
	}
}
