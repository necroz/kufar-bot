package rules

import (
	"encoding/json"
	"sort"
	"strings"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

const (
	// defaultSearchSort — сортировка Kufar по времени публикации (новые сверху).
	defaultSearchSort = "lst.d"
	// defaultSearchSize — размер страницы выдачи Kufar.
	defaultSearchSize = 50
)

// BuildSearchRequest переводит правило и параметры страницы в запрос к API
// Kufar. Цены уже хранятся в копейках; серверные фильтры переносятся как
// есть, а region/areas и флаги копируются без разделения с правилом.
func BuildSearchRequest(rule model.Rule, query, sortOrder, cursor string) kufar.SearchRequest {
	req := kufar.SearchRequest{
		Query:         strings.TrimSpace(query),
		Category:      strings.TrimSpace(rule.Category),
		Condition:     rule.Condition,
		Seller:        rule.Seller,
		PhotoOnly:     rule.PhotoOnly,
		KufarDelivery: rule.KufarDelivery,
		Exchange:      rule.Exchange,
		Sort:          sortOrder,
		Size:          defaultSearchSize,
		Cursor:        cursor,
	}
	if req.Sort == "" {
		req.Sort = defaultSearchSort
	}
	if rule.Region != nil {
		region := *rule.Region
		req.Region = &region
	}
	if len(rule.Areas) > 0 {
		req.Areas = append([]int(nil), rule.Areas...)
	}
	if rule.PriceMinKopecks != nil {
		minPrice := *rule.PriceMinKopecks
		req.PriceMinKopecks = &minPrice
	}
	if rule.PriceMaxKopecks != nil {
		maxPrice := *rule.PriceMaxKopecks
		req.PriceMaxKopecks = &maxPrice
	}
	return req
}

// requestKeyPayload — каноническое представление серверного запроса.
// Sort, Size и Cursor намеренно отсутствуют: они не меняют выборку.
type requestKeyPayload struct {
	Query           string `json:"query"`
	Category        string `json:"category,omitempty"`
	Region          *int   `json:"region,omitempty"`
	Areas           []int  `json:"areas,omitempty"`
	PriceMinKopecks *int64 `json:"price_min_kopecks,omitempty"`
	PriceMaxKopecks *int64 `json:"price_max_kopecks,omitempty"`
	Condition       string `json:"condition,omitempty"`
	Seller          string `json:"seller,omitempty"`
	PhotoOnly       bool   `json:"photo_only,omitempty"`
	KufarDelivery   bool   `json:"kufar_delivery,omitempty"`
	Exchange        bool   `json:"exchange,omitempty"`
}

// RequestKey возвращает стабильный ключ для группировки одинаковых
// запросов к Kufar. Учитываются Query и серверные фильтры, но не Sort,
// Size и Cursor; порядок Areas не влияет на ключ.
func RequestKey(req kufar.SearchRequest) string {
	var areas []int
	if len(req.Areas) > 0 {
		areas = append([]int(nil), req.Areas...)
		sort.Ints(areas)
	}
	var region *int
	if req.Region != nil {
		v := *req.Region
		region = &v
	}
	var minPrice, maxPrice *int64
	if req.PriceMinKopecks != nil {
		v := *req.PriceMinKopecks
		minPrice = &v
	}
	if req.PriceMaxKopecks != nil {
		v := *req.PriceMaxKopecks
		maxPrice = &v
	}
	payload := requestKeyPayload{
		Query:           strings.TrimSpace(req.Query),
		Category:        strings.TrimSpace(req.Category),
		Region:          region,
		Areas:           areas,
		PriceMinKopecks: minPrice,
		PriceMaxKopecks: maxPrice,
		Condition:       req.Condition,
		Seller:          req.Seller,
		PhotoOnly:       req.PhotoOnly,
		KufarDelivery:   req.KufarDelivery,
		Exchange:        req.Exchange,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		// Поля фиксированных типов не могут вернуть ошибку маршалинга;
		// fallback оставлен для полноты.
		return ""
	}
	return string(data)
}
