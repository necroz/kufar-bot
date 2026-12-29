package rules

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"kufar-bot/internal/kufar"
)

const minOtherSellers = 5

type dealGroup struct{ category, condition, title string }

// Сохраняем модель, память и комплектацию. Отбрасываем только пунктуацию
// и вводные слова. При неоднозначном названии сравнение пропускаем.
func comparableTitle(title string) string {
	tokens := strings.FieldsFunc(NormalizeText(title), func(r rune) bool { return !isWordRune(r) })
	words := tokens[:0]
	for _, word := range tokens {
		switch word {
		case "продам", "продаю", "продается", "продаётся", "срочно", "торг":
			continue
		case "ремонт", "запчасти", "запчастей", "куплю", "обмен", "неисправен", "нерабочий":
			return ""
		}
		words = append(words, word)
	}
	if len(words) == 0 {
		return ""
	}
	name := strings.Join(words, " ")
	if utf8.RuneCountInString(name) < 4 || strings.IndexFunc(name, unicode.IsLetter) < 0 {
		return ""
	}
	if len(words) == 1 && strings.IndexFunc(name, unicode.IsDigit) < 0 {
		return ""
	}
	return name
}

type offer struct {
	seller string
	price  int64
}

// markDeals использует только текущие результаты одного правила. Каждый
// продавец представлен одной минимальной ценой и исключён из своей выборки.
func markDeals(ads []kufar.Ad) {
	groups := map[dealGroup][]int{}
	for i, a := range ads {
		if a.PriceKopecks <= 0 || a.AccountID == "" || a.Category == "" || a.Condition == "" {
			continue
		}
		title := comparableTitle(a.Subject)
		if title == "" {
			continue
		}
		key := dealGroup{a.Category, a.Condition, title}
		groups[key] = append(groups[key], i)
	}
	for _, ids := range groups {
		if len(ids) <= minOtherSellers {
			continue
		}
		lows := map[string]int64{}
		for _, i := range ids {
			a := ads[i]
			if p := lows[a.AccountID]; p == 0 || a.PriceKopecks < p {
				lows[a.AccountID] = a.PriceKopecks
			}
		}
		if len(lows) <= minOtherSellers {
			continue
		}
		sorted := make([]offer, 0, len(lows))
		for seller, price := range lows {
			sorted = append(sorted, offer{seller, price})
		}
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].price < sorted[j].price })
		medians := map[string]int64{}
		count := len(sorted) - 1
		for skip, o := range sorted {
			priceAt := func(i int) int64 {
				if i >= skip {
					i++
				}
				return sorted[i].price
			}
			lo, hi := priceAt((count-1)/2), priceAt(count/2)
			medians[o.seller] = lo + (hi-lo)/2
		}
		for _, i := range ids {
			a := &ads[i]
			median := medians[a.AccountID]
			// Цена не выше 80% медианы, без переполнения и округления вверх.
			if a.PriceKopecks <= median/5*4+median%5*4/5 {
				a.DealMedian = median
				a.DealSellers = count
			}
		}
	}
}
