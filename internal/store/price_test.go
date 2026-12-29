package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"kufar-bot/internal/model"
)

func TestPriceMigrationAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + schemaV2 + `INSERT INTO meta VALUES('schema_version','2')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := formatTime(now.Add(-89 * 24 * time.Hour))
	mustUser(t, &Store{db: db}, 1, "alice", now)
	if _, err := db.Exec(`INSERT INTO rules(id,owner_id,name,queries,include_any,exclude_any,areas,interval_seconds,baseline_at,created_at,updated_at)
 VALUES(7,1,'test','["test"]','[]','[]','[]',1800,?,?,?)`, old, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO seen_ads VALUES(7,42,?,?)`, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deliveries VALUES(25,7,42,'item','https://kufar.by/item/42',10000)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, ok, err := st.GetRule(7)
	if err != nil || !ok || r.PriceDrop.Enabled() {
		t.Fatal(r, err)
	}
	prices, err := st.SeenPrices(7)
	if err != nil || prices[42] != 10000 {
		t.Fatal(prices, err)
	}
	entry := model.SeenAd{AdID: 42, ListedAt: now, Delivery: &model.Delivery{Title: "item", PreviousPriceKopecks: 10000, PriceKopecks: 9000}}
	if err := st.MarkSeen(7, []model.SeenAd{entry}, now); err != nil {
		t.Fatal(err)
	}
	items, err := st.Deliveries(1, 7, 100, 10)
	if err != nil || len(items) != 2 || items[1].Cursor != 25 || items[1].PriceKopecks != 10000 || formatTime(items[1].SentAt) != old || items[0].Cursor <= 25 {
		t.Fatal(items, err)
	}
	if _, err := st.PruneSeen(now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	items, err = st.Deliveries(1, 7, 100, 10)
	if err != nil || len(items) != 1 || items[0].PriceKopecks != 9000 || !items[0].SentAt.Equal(now) {
		t.Fatal(items, err)
	}
	if _, err := st.PruneSeen(now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	prices, err = st.SeenPrices(7)
	if err != nil || len(prices) != 0 {
		t.Fatal(prices, err)
	}
}
