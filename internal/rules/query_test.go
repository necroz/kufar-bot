package rules

import (
	"testing"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestBuildSearchRequestMapsAllFilters(t *testing.T) {
	rule := model.Rule{
		Category:        "123",
		Region:          intPtr(2),
		Areas:           []int{5, 6},
		PriceMinKopecks: int64Ptr(10000),
		PriceMaxKopecks: int64Ptr(30000),
		Condition:       "used",
		Seller:          "private",
		PhotoOnly:       true,
		KufarDelivery:   true,
		Exchange:        true,
	}

	req := BuildSearchRequest(rule, "  Keenetic  ", "", "")

	if req.Query != "Keenetic" {
		t.Fatalf("Query = %q, ожидалось Keenetic", req.Query)
	}
	if req.Category != "123" {
		t.Fatalf("Category = %q, ожидалось 123", req.Category)
	}
	if req.Region == nil || *req.Region != 2 {
		t.Fatalf("Region = %v, ожидалось 2", req.Region)
	}
	if len(req.Areas) != 2 || req.Areas[0] != 5 || req.Areas[1] != 6 {
		t.Fatalf("Areas = %v, ожидалось [5 6]", req.Areas)
	}
	if req.PriceMinKopecks == nil || *req.PriceMinKopecks != 10000 {
		t.Fatalf("PriceMinKopecks = %v, ожидалось 10000", req.PriceMinKopecks)
	}
	if req.PriceMaxKopecks == nil || *req.PriceMaxKopecks != 30000 {
		t.Fatalf("PriceMaxKopecks = %v, ожидалось 30000", req.PriceMaxKopecks)
	}
	if req.Condition != "used" {
		t.Fatalf("Condition = %q, ожидалось used", req.Condition)
	}
	if req.Seller != "private" {
		t.Fatalf("Seller = %q, ожидалось private", req.Seller)
	}
	if !req.PhotoOnly || !req.KufarDelivery || !req.Exchange {
		t.Fatalf("флаги не перенесены: %+v", req)
	}
	if req.Sort != "lst.d" {
		t.Fatalf("Sort по умолчанию = %q, ожидалось lst.d", req.Sort)
	}
	if req.Size != 50 {
		t.Fatalf("Size = %d, ожидалось 50", req.Size)
	}
	if req.Cursor != "" {
		t.Fatalf("Cursor = %q, ожидалось пусто", req.Cursor)
	}
}

func TestBuildSearchRequestDefaultsAndOverrides(t *testing.T) {
	rule := model.Rule{
		PriceMaxKopecks: int64Ptr(30000),
		Condition:       "new",
		Seller:          "company",
	}
	req := BuildSearchRequest(rule, "Keenetic", "prc.a", "cursor-1")

	if req.Sort != "prc.a" {
		t.Fatalf("Sort = %q, ожидалось prc.a", req.Sort)
	}
	if req.Size != 50 {
		t.Fatalf("Size = %d, ожидалось 50", req.Size)
	}
	if req.Cursor != "cursor-1" {
		t.Fatalf("Cursor = %q, ожидалось cursor-1", req.Cursor)
	}
	if req.PriceMinKopecks != nil || req.PriceMaxKopecks == nil || *req.PriceMaxKopecks != 30000 {
		t.Fatalf("цены перенесены неверно: min=%v max=%v", req.PriceMinKopecks, req.PriceMaxKopecks)
	}
	if req.Condition != "new" || req.Seller != "company" {
		t.Fatalf("condition/seller = %q/%q, ожидалось new/company", req.Condition, req.Seller)
	}
	if req.Region != nil || len(req.Areas) != 0 {
		t.Fatalf("география должна отсутствовать: region=%v areas=%v", req.Region, req.Areas)
	}
}

func TestBuildSearchRequestDoesNotAliasRule(t *testing.T) {
	rule := model.Rule{
		Region:          intPtr(5),
		Areas:           []int{15, 16},
		PriceMinKopecks: int64Ptr(100),
	}
	req := BuildSearchRequest(rule, "query", "", "")
	if req.Region == rule.Region {
		t.Fatal("Region не должен разделять указатель с правилом")
	}
	if len(req.Areas) > 0 && &req.Areas[0] == &rule.Areas[0] {
		t.Fatal("Areas не должны разделять массив с правилом")
	}
	if req.PriceMinKopecks == rule.PriceMinKopecks {
		t.Fatal("PriceMinKopecks не должен разделять указатель с правилом")
	}
	*req.Region = 1
	req.Areas[0] = 1
	*req.PriceMinKopecks = 999
	if *rule.Region != 5 || rule.Areas[0] != 15 || *rule.PriceMinKopecks != 100 {
		t.Fatal("изменение запроса изменило правило")
	}
}

func TestRequestKeyStableAndFilterSensitive(t *testing.T) {
	base := kufar.SearchRequest{
		Query:           "Keenetic",
		Category:        "123",
		Region:          intPtr(2),
		Areas:           []int{5, 6},
		PriceMinKopecks: int64Ptr(10000),
		PriceMaxKopecks: int64Ptr(30000),
		Condition:       "used",
		Seller:          "private",
		PhotoOnly:       true,
		KufarDelivery:   true,
		Exchange:        true,
		Sort:            "lst.d",
		Size:            50,
		Cursor:          "",
	}

	key := RequestKey(base)
	if key == "" {
		t.Fatal("ключ не должен быть пустым")
	}

	t.Run("Sort/Size/Cursor не влияют", func(t *testing.T) {
		other := base
		other.Sort = "prc.a"
		other.Size = 10
		other.Cursor = "next"
		if got := RequestKey(other); got != key {
			t.Fatalf("ключ изменился при смене Sort/Size/Cursor: %q != %q", got, key)
		}
	})

	t.Run("порядок areas не влияет", func(t *testing.T) {
		other := base
		other.Areas = []int{6, 5}
		if got := RequestKey(other); got != key {
			t.Fatalf("ключ зависит от порядка areas: %q != %q", got, key)
		}
	})

	t.Run("копия запроса даёт тот же ключ", func(t *testing.T) {
		other := base
		other.Region = intPtr(2)
		other.Areas = []int{5, 6}
		other.PriceMinKopecks = int64Ptr(10000)
		other.PriceMaxKopecks = int64Ptr(30000)
		if got := RequestKey(other); got != key {
			t.Fatalf("одинаковые запросы дали разные ключи: %q != %q", got, key)
		}
	})

	t.Run("изменение фильтров меняет ключ", func(t *testing.T) {
		cases := map[string]func(*kufar.SearchRequest){
			"query":        func(r *kufar.SearchRequest) { r.Query = "TP-Link" },
			"category":     func(r *kufar.SearchRequest) { r.Category = "456" },
			"region":       func(r *kufar.SearchRequest) { r.Region = intPtr(5) },
			"areas":        func(r *kufar.SearchRequest) { r.Areas = []int{5} },
			"priceMin":     func(r *kufar.SearchRequest) { r.PriceMinKopecks = int64Ptr(20000) },
			"priceMax":     func(r *kufar.SearchRequest) { r.PriceMaxKopecks = int64Ptr(40000) },
			"priceNil":     func(r *kufar.SearchRequest) { r.PriceMaxKopecks = nil },
			"condition":    func(r *kufar.SearchRequest) { r.Condition = "new" },
			"seller":       func(r *kufar.SearchRequest) { r.Seller = "company" },
			"photoOnly":    func(r *kufar.SearchRequest) { r.PhotoOnly = false },
			"delivery":     func(r *kufar.SearchRequest) { r.KufarDelivery = false },
			"exchange":     func(r *kufar.SearchRequest) { r.Exchange = false },
			"regionToNil":  func(r *kufar.SearchRequest) { r.Region = nil },
			"areasToEmpty": func(r *kufar.SearchRequest) { r.Areas = nil },
		}
		for name, mutate := range cases {
			t.Run(name, func(t *testing.T) {
				changed := base
				changed.Region = nil
				if base.Region != nil {
					changed.Region = intPtr(*base.Region)
				}
				changed.Areas = append([]int(nil), base.Areas...)
				if base.PriceMinKopecks != nil {
					changed.PriceMinKopecks = int64Ptr(*base.PriceMinKopecks)
				}
				if base.PriceMaxKopecks != nil {
					changed.PriceMaxKopecks = int64Ptr(*base.PriceMaxKopecks)
				}
				mutate(&changed)
				if got := RequestKey(changed); got == key {
					t.Fatalf("ключ не изменился при смене %s", name)
				}
			})
		}
	})
}
