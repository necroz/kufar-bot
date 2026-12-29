package rules

import (
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/store"
)

// Фильтруем отдельную копию выдачи владельца после объединения запросов.
func visibleAds(st *store.Store, owner int64, ads []kufar.Ad) ([]kufar.Ad, error) {
	blocked, err := st.BlockedSellers(owner)
	if err != nil {
		return nil, err
	}
	if len(blocked) == 0 {
		return ads, nil
	}
	hide := make(map[string]bool, len(blocked))
	for _, v := range blocked {
		hide[v.Account] = true
	}
	out := make([]kufar.Ad, 0, len(ads))
	for _, a := range ads {
		if !hide[a.AccountID] {
			out = append(out, a)
		}
	}
	return out, nil
}
