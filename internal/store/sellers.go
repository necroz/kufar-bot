package store

const schemaV5 = `
ALTER TABLE library ADD COLUMN seller TEXT NOT NULL DEFAULT '';
CREATE TABLE blocked_sellers(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 owner_id INTEGER NOT NULL REFERENCES users(telegram_id) ON DELETE CASCADE,
 seller TEXT NOT NULL, title TEXT NOT NULL,
 UNIQUE(owner_id,seller)
);`

func (s *Store) BlockSeller(owner, adID int64) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO blocked_sellers(owner_id,seller,title)
 SELECT owner_id,seller,title FROM library WHERE owner_id=? AND ad_id=? AND seller!=''
 ON CONFLICT(owner_id,seller) DO NOTHING`, owner, adID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) UnblockSeller(owner, id int64) error {
	_, err := s.db.Exec("DELETE FROM blocked_sellers WHERE owner_id=? AND id=?", owner, id)
	return err
}

type SellerBlock struct {
	ID             int64
	Account, Title string
}

func (s *Store) BlockedSellers(owner int64) ([]SellerBlock, error) {
	rows, err := s.db.Query("SELECT id,seller,title FROM blocked_sellers WHERE owner_id=? ORDER BY id DESC", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SellerBlock
	for rows.Next() {
		var v SellerBlock
		if err := rows.Scan(&v.ID, &v.Account, &v.Title); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
