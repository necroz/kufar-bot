// Package kufar содержит HTTP-клиент публичного API Kufar, модели
// объявлений, справочники географии и категорий.
package kufar

import "time"

// SearchRequest — параметры поискового запроса к API Kufar.
type SearchRequest struct {
	Query           string
	Category        string
	Region          *int
	Areas           []int
	PriceMinKopecks *int64
	PriceMaxKopecks *int64
	Condition       string
	Seller          string
	PhotoOnly       bool
	KufarDelivery   bool
	Exchange        bool
	Sort            string
	Size            int
	Cursor          string
}

// Ad — объявление Kufar в нормализованном виде.
type Ad struct {
	AccountID   string
	DealMedian  int64
	DealSellers int
	// Заполняется монитором только в копии для уведомления о снижении.
	PreviousPriceKopecks int64 `json:"-"`

	ID           int64
	Subject      string
	Body         string
	PriceKopecks int64
	PriceUSD     int64
	ListTime     time.Time
	URL          string
	CompanyAd    bool
	Category     string
	Region       string
	City         string
	Condition    string
	Images       []string
}

// SearchResponse — страница результатов поиска.
type SearchResponse struct {
	Total      int
	Ads        []Ad
	NextCursor string
}

// Category — категория из дерева категорий Kufar; ParentName пуст для корневых.
type Category struct {
	ID         string
	Name       string
	ParentName string
}
