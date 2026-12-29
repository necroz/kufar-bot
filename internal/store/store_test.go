package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"kufar-bot/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustUser(t *testing.T, st *Store, id int64, username string, now time.Time) model.User {
	t.Helper()
	u, err := st.EnsureUser(id, username, now)
	if err != nil {
		t.Fatalf("EnsureUser(%d): %v", id, err)
	}
	return u
}

func mustRule(t *testing.T, st *Store, ownerID int64, name string, now time.Time) int64 {
	t.Helper()
	id, err := st.CreateRule(model.Rule{
		OwnerID:         ownerID,
		Name:            name,
		Queries:         []string{"iphone"},
		IncludeAny:      []string{"256gb"},
		ExcludeAny:      []string{"broken"},
		MatchIn:         "title",
		Category:        "mobile",
		Condition:       "used",
		Seller:          "private",
		Areas:           []int{1, 2},
		PhotoOnly:       true,
		KufarDelivery:   true,
		Exchange:        false,
		IntervalSeconds: 120,
		Enabled:         true,
		BaselineAt:      now,
		CreatedAt:       now,
		UpdatedAt:       now,
	})
	if err != nil {
		t.Fatalf("CreateRule(%s): %v", name, err)
	}
	return id
}

func TestStoreUserIsolationOnDelete(t *testing.T) {
	st := newTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	mustUser(t, st, 1, "alice", now)
	mustUser(t, st, 2, "bob", now)
	ruleA := mustRule(t, st, 1, "rule A", now)
	ruleB := mustRule(t, st, 2, "rule B", now)

	if err := st.MarkSeen(ruleA, []model.SeenAd{{AdID: 10, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen A: %v", err)
	}
	if err := st.MarkSeen(ruleB, []model.SeenAd{{AdID: 20, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen B: %v", err)
	}

	if err := st.DeleteUser(1); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	if _, ok, err := st.GetUser(1); err != nil || ok {
		t.Fatalf("user A should be deleted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.GetRule(ruleA); err != nil || ok {
		t.Fatalf("rule A should be deleted: ok=%v err=%v", ok, err)
	}
	seenA, err := st.SeenIDs(ruleA)
	if err != nil {
		t.Fatalf("SeenIDs A: %v", err)
	}
	if len(seenA) != 0 {
		t.Fatalf("seen A should be deleted, got %v", seenA)
	}

	if _, ok, err := st.GetUser(2); err != nil || !ok {
		t.Fatalf("user B should remain: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.GetRule(ruleB); err != nil || !ok {
		t.Fatalf("rule B should remain: ok=%v err=%v", ok, err)
	}
	seenB, err := st.SeenIDs(ruleB)
	if err != nil {
		t.Fatalf("SeenIDs B: %v", err)
	}
	if !seenB[20] {
		t.Fatalf("seen B should remain, got %v", seenB)
	}
}

func TestStoreNoAdminColumn(t *testing.T) {
	st := newTestStore(t)
	rows, err := st.db.Query("PRAGMA table_info(users)")
	if err != nil {
		t.Fatalf("PRAGMA table_info: %v", err)
	}
	defer rows.Close()

	cols := []string{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(cols) == 0 {
		t.Fatal("users table has no columns")
	}
	for _, c := range cols {
		switch c {
		case "admin", "role", "is_admin":
			t.Fatalf("users table must not have column %q; columns=%v", c, cols)
		}
	}
}

func TestStoreParameterizedWeirdStrings(t *testing.T) {
	st := newTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustUser(t, st, 1, "alice", now)

	weird := "x'); DROP TABLE rules;--"
	id := mustRule(t, st, 1, weird, now)

	r, ok, err := st.GetRule(id)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if r.Name != weird {
		t.Fatalf("name = %q, want %q", r.Name, weird)
	}
	if n, err := st.CountRules(); err != nil || n != 1 {
		t.Fatalf("CountRules = %d, err=%v; want 1", n, err)
	}
}

func TestStoreActiveRulesExcludeBlockedAndPaused(t *testing.T) {
	st := newTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	mustUser(t, st, 1, "ok", now)
	mustUser(t, st, 2, "blocked", now)
	mustUser(t, st, 3, "paused", now)
	mustUser(t, st, 4, "disabled", now)

	active := mustRule(t, st, 1, "active", now)
	mustRule(t, st, 2, "blocked rule", now)
	mustRule(t, st, 3, "paused rule", now)
	disabledRule := mustRule(t, st, 4, "disabled rule", now)

	if err := st.BlockUser(2, true, now); err != nil {
		t.Fatalf("BlockUser: %v", err)
	}
	if err := st.SetNotificationsPaused(3, true, now); err != nil {
		t.Fatalf("SetNotificationsPaused: %v", err)
	}
	if err := st.SetRuleEnabled(disabledRule, false, now); err != nil {
		t.Fatalf("SetRuleEnabled: %v", err)
	}

	got, err := st.ListActiveRules()
	if err != nil {
		t.Fatalf("ListActiveRules: %v", err)
	}
	if len(got) != 1 || got[0].ID != active {
		t.Fatalf("ListActiveRules = %+v, want only rule %d", got, active)
	}
}

func TestStoreUpdateCriteriaClearsSeenAndResetsBaseline(t *testing.T) {
	st := newTestStore(t)
	baseline := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 23, 12, 30, 0, 0, time.UTC)

	mustUser(t, st, 1, "alice", baseline)
	id := mustRule(t, st, 1, "old", baseline)
	if err := st.MarkSeen(id, []model.SeenAd{{AdID: 1, ListedAt: baseline}, {AdID: 2, ListedAt: baseline}}, baseline); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}

	r, ok, err := st.GetRule(id)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	r.Name = "new"
	r.Queries = []string{"macbook"}
	r.IncludeAny = []string{"m1"}
	r.ExcludeAny = nil
	r.Areas = []int{7}
	r.PriceMinKopecks = ptrInt64(100000)
	r.PriceMaxKopecks = ptrInt64(200000)
	r.IntervalSeconds = 300

	if err := st.UpdateRuleCriteria(r, now); err != nil {
		t.Fatalf("UpdateRuleCriteria: %v", err)
	}

	seen, err := st.SeenIDs(id)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("seen should be empty, got %v", seen)
	}
	updated, ok, err := st.GetRule(id)
	if err != nil || !ok {
		t.Fatalf("GetRule after update: ok=%v err=%v", ok, err)
	}
	if !updated.BaselineAt.Equal(now) {
		t.Fatalf("baseline_at = %v, want %v", updated.BaselineAt, now)
	}
	if updated.Name != "new" || len(updated.Queries) != 1 || updated.Queries[0] != "macbook" {
		t.Fatalf("criteria not updated: %+v", updated)
	}
	if len(updated.Areas) != 1 || updated.Areas[0] != 7 {
		t.Fatalf("areas not updated: %v", updated.Areas)
	}
}

func TestStorePruneSeen(t *testing.T) {
	st := newTestStore(t)
	old := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cutoff := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	mustUser(t, st, 1, "alice", old)
	id := mustRule(t, st, 1, "rule", old)
	if err := st.MarkSeen(id, []model.SeenAd{{AdID: 1, ListedAt: old}}, old); err != nil {
		t.Fatalf("MarkSeen old: %v", err)
	}
	if err := st.MarkSeen(id, []model.SeenAd{{AdID: 2, ListedAt: recent}}, recent); err != nil {
		t.Fatalf("MarkSeen recent: %v", err)
	}

	deleted, err := st.PruneSeen(cutoff)
	if err != nil {
		t.Fatalf("PruneSeen: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	seen, err := st.SeenIDs(id)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if seen[1] || !seen[2] || len(seen) != 1 {
		t.Fatalf("seen after prune = %v, want only 2", seen)
	}
}

func TestStoreRuleRoundTripAndLifecycle(t *testing.T) {
	st := newTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	u := mustUser(t, st, 42, "alice", now)
	if u.Username != "alice" || !u.CreatedAt.Equal(now) || !u.LastSeenAt.Equal(now) {
		t.Fatalf("EnsureUser = %+v", u)
	}
	later := now.Add(time.Hour)
	u2, err := st.EnsureUser(42, "alice2", later)
	if err != nil {
		t.Fatalf("EnsureUser update: %v", err)
	}
	if !u2.CreatedAt.Equal(now) || !u2.LastSeenAt.Equal(later) || u2.Username != "alice2" {
		t.Fatalf("EnsureUser update = %+v", u2)
	}

	if err := st.BlockUser(42, true, later); err != nil {
		t.Fatalf("BlockUser: %v", err)
	}
	total, blocked, err := st.CountUsers()
	if err != nil || total != 1 || blocked != 1 {
		t.Fatalf("CountUsers = %d,%d err=%v", total, blocked, err)
	}
	if err := st.BlockUser(42, false, later); err != nil {
		t.Fatalf("unblock: %v", err)
	}
	if err := st.SetNotificationsPaused(42, true, later); err != nil {
		t.Fatalf("pause: %v", err)
	}
	us, err := st.ListUsers(10, 0)
	if err != nil || len(us) != 1 {
		t.Fatalf("ListUsers = %+v err=%v", us, err)
	}
	if us[0].BlockedAt != nil || us[0].NotificationsPausedAt == nil {
		t.Fatalf("user flags = %+v", us[0])
	}

	pref := mustUser(t, st, 7, "", now)
	if pref.TelegramID != 7 {
		t.Fatalf("bad user %+v", pref)
	}

	region := 5
	pmin, pmax := int64(1000), int64(5000)
	baseline := now
	rule := model.Rule{
		OwnerID:             42,
		Name:                "iphone",
		Queries:             []string{"iphone 15", "iphone 16"},
		IncludeAny:          []string{"pro"},
		ExcludeAny:          []string{"parts"},
		MatchIn:             "title_description",
		Category:            "mobile",
		Condition:           "used",
		Seller:              "private",
		Region:              &region,
		Areas:               []int{1, 2, 3},
		PriceMinKopecks:     &pmin,
		PriceMaxKopecks:     &pmax,
		PhotoOnly:           true,
		KufarDelivery:       true,
		Exchange:            true,
		IntervalSeconds:     120,
		Enabled:             true,
		BaselineAt:          baseline,
		LastPollAt:          &later,
		LastSuccessAt:       &later,
		LastNewAt:           &later,
		LastError:           "",
		ConsecutiveFailures: 0,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	id, err := st.CreateRule(rule)
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	got, ok, err := st.GetRule(id)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if got.OwnerID != 42 || got.Name != rule.Name || got.Region == nil || *got.Region != region ||
		len(got.Areas) != 3 || got.PriceMinKopecks == nil || *got.PriceMinKopecks != pmin ||
		got.PriceMaxKopecks == nil || *got.PriceMaxKopecks != pmax || !got.PhotoOnly ||
		!got.KufarDelivery || !got.Exchange || got.IntervalSeconds != 120 || !got.Enabled ||
		!got.BaselineAt.Equal(baseline) || got.LastPollAt == nil || !got.LastPollAt.Equal(later) {
		t.Fatalf("rule round-trip mismatch: %+v", got)
	}

	list, err := st.ListRulesByOwner(42)
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("ListRulesByOwner = %+v err=%v", list, err)
	}

	// Ошибка опроса увеличивает счётчик, успех сбрасывает его и сохраняет last_new_at.
	if n1, err := st.RecordPollFailure(id, later, "boom"); err != nil || n1 != 1 {
		t.Fatalf("RecordPollFailure 1: n=%d err=%v", n1, err)
	}
	n2, err := st.RecordPollFailure(id, later.Add(time.Minute), "boom2")
	if err != nil || n2 != 2 {
		t.Fatalf("RecordPollFailure 2: n=%d err=%v", n2, err)
	}
	failed, _, _ := st.GetRule(id)
	if failed.ConsecutiveFailures != 2 || failed.LastError != "boom2" {
		t.Fatalf("failure state = %+v", failed)
	}
	newAt := later.Add(2 * time.Minute)
	if err := st.RecordPollSuccess(id, newAt, &newAt); err != nil {
		t.Fatalf("RecordPollSuccess: %v", err)
	}
	okRule, _, _ := st.GetRule(id)
	if okRule.ConsecutiveFailures != 0 || okRule.LastError != "" || okRule.LastNewAt == nil ||
		!okRule.LastNewAt.Equal(newAt) || okRule.LastSuccessAt == nil || !okRule.LastSuccessAt.Equal(newAt) {
		t.Fatalf("success state = %+v", okRule)
	}

	if err := st.DeleteRule(id); err != nil {
		t.Fatalf("DeleteRule: %v", err)
	}
	if _, ok, err := st.GetRule(id); err != nil || ok {
		t.Fatalf("rule should be deleted: ok=%v err=%v", ok, err)
	}
}

func ptrInt64(v int64) *int64 { return &v }

func TestHistoryRetentionAndCriteriaReset(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UTC()
	mustUser(t, st, 1, "u", now)
	id := mustRule(t, st, 1, "r", now)
	for i := int64(1); i <= 2; i++ {
		if err := st.MarkSeen(id, []model.SeenAd{{AdID: i, ListedAt: now, Delivery: &model.Delivery{Title: "test"}}}, now.Add(-time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.PruneSeen(now.Add(-90 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	items, err := st.Deliveries(1, id, 100, 10)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	r, _, err := st.GetRule(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuleCriteria(r, now); err != nil {
		t.Fatal(err)
	}
	items, err = st.Deliveries(1, id, 100, 10)
	if err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestUpgradeV1KeepsSeenWithoutInventingHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + `INSERT INTO meta(key,value) VALUES ('schema_version','1');`); err != nil {
		t.Fatal(err)
	}
	legacy := &Store{db: db}
	now := time.Now().UTC()
	mustUser(t, legacy, 1, "alice", now)
	id := int64(1)
	if _, err := db.Exec(`INSERT INTO rules(id,owner_id,name,queries,include_any,exclude_any,areas,interval_seconds,baseline_at,created_at,updated_at)
 VALUES(1,1,'old','["test"]','[]','[]','[]',1800,?,?,?)`, formatTime(now), formatTime(now), formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO seen_ads VALUES(1,1,?,?)`, formatTime(now), formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		seen, err := st.SeenIDs(id)
		if err != nil || !seen[1] {
			t.Fatal(seen, err)
		}
		items, err := st.Deliveries(1, id, 100, 10)
		if err != nil || len(items) != i {
			t.Fatal(items, err)
		}
		if i == 0 {
			if err := st.MarkSeen(id, []model.SeenAd{{AdID: 2, ListedAt: now, Delivery: &model.Delivery{Title: "new"}}}, now); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
