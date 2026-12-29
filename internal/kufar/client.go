package kufar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// minRequestIntervalFloor — минимальная пауза между любыми запросами к Kufar.
	minRequestIntervalFloor = 400 * time.Millisecond
	// defaultRequestTimeout — таймаут одного HTTP-запроса к Kufar.
	defaultRequestTimeout = 15 * time.Second
	// maxAttempts — общее число попыток запроса, включая первую.
	maxAttempts = 3
	// maxBackoffJitter — верхняя граница случайной добавки к экспоненциальной паузе.
	maxBackoffJitter = 250 * time.Millisecond
	// maxResponseBytes ограничивает размер читаемого ответа API.
	maxResponseBytes = 10 << 20
	// maxRetryAfter ограничивает серверную паузу 429, чтобы не блокировать воркер.
	maxRetryAfter = 60 * time.Second
	// browserUserAgent — браузерный User-Agent для публичного веб-API Kufar.
	browserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// Client — HTTP-клиент публичного API Kufar с ограничением темпа запросов,
// ретраями и кэшем категорий.
type Client struct {
	baseURL     string
	httpClient  *http.Client
	proxyErr    error
	minInterval time.Duration
	now         func() time.Time
	sleep       func(time.Duration)
	// interruptibleSleep истинно для штатного time.Sleep: ожидание можно
	// прервать отменой контекста. WithClock подменяет sleep целиком.
	interruptibleSleep bool

	rateMu      sync.Mutex
	lastRequest time.Time

	cacheMu          sync.Mutex
	categories       []Category
	categoriesLoaded bool
}

// ClientOption настраивает клиент при создании.
type ClientOption func(*Client)

// NewClient создаёт клиент Kufar. minInterval меньше 400 мс принудительно
// поднимается до 400 мс; opts применяются после значений по умолчанию.
func NewClient(baseURL string, minInterval time.Duration, opts ...ClientOption) *Client {
	if minInterval < minRequestIntervalFloor {
		minInterval = minRequestIntervalFloor
	}
	c := &Client{
		baseURL:            strings.TrimRight(baseURL, "/"),
		httpClient:         &http.Client{Timeout: defaultRequestTimeout},
		minInterval:        minInterval,
		now:                time.Now,
		sleep:              time.Sleep,
		interruptibleSleep: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// WithHTTPClient заменяет HTTP-клиент (например, для httptest).
func WithHTTPClient(h *http.Client) ClientOption {
	return func(c *Client) {
		if h != nil {
			c.httpClient = h
		}
	}
}

// WithProxyURL направляет запросы к Kufar через HTTP/SOCKS-прокси.
// Пустая строка отключает прокси. Некорректный URL фиксируется как ошибка
// клиента без логирования самого URL (в нём могут быть учётные данные).
func WithProxyURL(raw string) ClientOption {
	return func(c *Client) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		proxyURL, err := url.Parse(raw)
		if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
			c.proxyErr = errors.New("kufar: некорректный URL прокси")
			return
		}
		if c.httpClient == nil {
			c.httpClient = &http.Client{Timeout: defaultRequestTimeout}
		}
		var transport *http.Transport
		if existing, ok := c.httpClient.Transport.(*http.Transport); ok {
			transport = existing.Clone()
		} else if c.httpClient.Transport == nil {
			if base, ok := http.DefaultTransport.(*http.Transport); ok {
				transport = base.Clone()
			} else {
				transport = &http.Transport{}
			}
		} else {
			transport = &http.Transport{}
		}
		transport.Proxy = http.ProxyURL(proxyURL)
		c.httpClient.Transport = transport
	}
}

// WithClock заменяет часы и функцию ожидания (для тестов лимитера и ретраев).
func WithClock(now func() time.Time, sleep func(time.Duration)) ClientOption {
	return func(c *Client) {
		if now != nil {
			c.now = now
		}
		if sleep != nil {
			c.sleep = sleep
			c.interruptibleSleep = false
		}
	}
}

// Search выполняет поиск объявлений через rendered-paginated API Kufar.
func (c *Client) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	endpoint := c.baseURL + "/search-api/v2/search/rendered-paginated"
	q := url.Values{}

	if query := strings.TrimSpace(req.Query); query != "" {
		q.Set("query", query)
	}
	if category := strings.TrimSpace(req.Category); category != "" {
		q.Set("cat", category)
	}
	if req.Region != nil {
		q.Set("rgn", strconv.Itoa(*req.Region))
	}
	if len(req.Areas) > 0 {
		areas := make([]string, 0, len(req.Areas))
		for _, id := range req.Areas {
			areas = append(areas, strconv.Itoa(id))
		}
		q.Set("ar", "v.or:"+strings.Join(areas, ","))
	}
	if req.PriceMinKopecks != nil || req.PriceMaxKopecks != nil {
		minPrice := int64(0)
		maxPrice := int64(1000000000)
		if req.PriceMinKopecks != nil {
			minPrice = *req.PriceMinKopecks
		}
		if req.PriceMaxKopecks != nil {
			maxPrice = *req.PriceMaxKopecks
		}
		q.Set("prc", fmt.Sprintf("r:%d,%d", minPrice, maxPrice))
	}
	switch req.Condition {
	case "used":
		q.Set("cnd", "1")
	case "new":
		q.Set("cnd", "2")
	}
	switch req.Seller {
	case "private":
		q.Set("cmp", "0")
	case "company":
		q.Set("cmp", "1")
	}
	if req.PhotoOnly {
		q.Set("oph", "1")
	}
	if req.KufarDelivery {
		q.Set("dle", "1")
	}
	if req.Exchange {
		q.Set("pse", "1")
	}
	sortOrder := req.Sort
	if sortOrder == "" {
		sortOrder = "lst.d"
	}
	q.Set("sort", sortOrder)
	size := req.Size
	if size <= 0 {
		size = 50
	}
	q.Set("size", strconv.Itoa(size))
	if req.Cursor != "" {
		q.Set("cursor", req.Cursor)
	}
	q.Set("lang", "ru")

	var payload searchAPIResponse
	if err := c.doJSON(ctx, endpoint, q, &payload); err != nil {
		return SearchResponse{}, err
	}
	return parseSearchResponse(payload)
}

type searchAPIResponse struct {
	Ads        []apiAd `json:"ads"`
	Total      int     `json:"total"`
	Pagination struct {
		Pages []apiPage `json:"pages"`
	} `json:"pagination"`
}

type apiPage struct {
	Label string  `json:"label"`
	Token *string `json:"token"`
}

type apiAd struct {
	AccountID    jsonString `json:"account_id"`
	AdID         int64      `json:"ad_id"`
	Subject      string     `json:"subject"`
	Body         *string    `json:"body"`
	BodyShort    *string    `json:"body_short"`
	PriceBYN     jsonString `json:"price_byn"`
	PriceUSD     jsonString `json:"price_usd"`
	ListTime     string     `json:"list_time"`
	AdLink       string     `json:"ad_link"`
	CompanyAd    bool       `json:"company_ad"`
	Category     string     `json:"category"`
	AdParameters []apiParam `json:"ad_parameters"`
	Images       []apiImage `json:"images"`
}

type apiParam struct {
	P  string     `json:"p"`
	V  jsonString `json:"v"`
	VL jsonString `json:"vl"`
}

type apiImage struct {
	ID           jsonString `json:"id"`
	MediaStorage string     `json:"media_storage"`
	Path         string     `json:"path"`
	YamsStorage  bool       `json:"yams_storage"`
}

// jsonString принимает строку или число из JSON и приводит к строке.
type jsonString string

// UnmarshalJSON реализует разбор строк, чисел, булевых значений, null и
// массивов простых значений (некоторые параметры Kufar приходят списком).
func (s *jsonString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = ""
		return nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*s = jsonString(value)
		return nil
	}
	if trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(data, &items); err == nil {
			parts := make([]string, 0, len(items))
			for _, item := range items {
				var str string
				if json.Unmarshal(item, &str) == nil {
					parts = append(parts, str)
				} else {
					parts = append(parts, strings.TrimSpace(string(item)))
				}
			}
			*s = jsonString(strings.Join(parts, ", "))
			return nil
		}
	}
	*s = jsonString(trimmed)
	return nil
}

func (p apiParam) value() string {
	if p.VL != "" {
		return string(p.VL)
	}
	return string(p.V)
}

func parseSearchResponse(payload searchAPIResponse) (SearchResponse, error) {
	resp := SearchResponse{
		Total: payload.Total,
		Ads:   make([]Ad, 0, len(payload.Ads)),
	}
	for _, page := range payload.Pagination.Pages {
		if page.Label == "next" && page.Token != nil {
			resp.NextCursor = *page.Token
			break
		}
	}
	for _, raw := range payload.Ads {
		ad := Ad{
			ID: raw.AdID, AccountID: strings.TrimSpace(string(raw.AccountID)),
			Subject:      raw.Subject,
			PriceKopecks: parsePrice(string(raw.PriceBYN)),
			PriceUSD:     parsePrice(string(raw.PriceUSD)),
			URL:          raw.AdLink,
			CompanyAd:    raw.CompanyAd,
			Category:     raw.Category,
		}
		if raw.Body != nil && *raw.Body != "" {
			ad.Body = *raw.Body
		} else if raw.BodyShort != nil {
			ad.Body = *raw.BodyShort
		}
		if raw.ListTime != "" {
			t, err := time.Parse(time.RFC3339, raw.ListTime)
			if err != nil {
				return SearchResponse{}, fmt.Errorf("kufar: не удалось разобрать list_time объявления %d", raw.AdID)
			}
			ad.ListTime = t
		}
		for _, param := range raw.AdParameters {
			switch param.P {
			case "region":
				ad.Region = param.value()
			case "area":
				ad.City = param.value()
			case "condition":
				ad.Condition = param.value()
			case "category":
				if ad.Category == "" {
					ad.Category = string(param.V)
				}
			}
		}
		for _, img := range raw.Images {
			if imageURL := buildImageURL(img); imageURL != "" {
				ad.Images = append(ad.Images, imageURL)
			}
		}
		resp.Ads = append(resp.Ads, ad)
	}
	return resp, nil
}

func parsePrice(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return value
}

func buildImageURL(img apiImage) string {
	if img.MediaStorage == "yams" || (img.MediaStorage == "" && img.YamsStorage) {
		id := string(img.ID)
		if id == "" {
			return ""
		}
		dir := id
		if len(id) >= 2 {
			dir = id[:2]
		}
		return fmt.Sprintf("https://yams.kufar.by/api/v1/kufar-ads/images/%s/%s.jpg?rule=gallery", dir, id)
	}
	if img.MediaStorage == "rms" || img.MediaStorage == "" {
		path := strings.TrimLeft(img.Path, "/")
		if path == "" {
			return ""
		}
		return "https://rms.kufar.by/v1/gallery/" + path
	}
	return ""
}

// doJSON выполняет GET с лимитером, ретраями (3 попытки, backoff + jitter,
// Retry-After на 429) и разбирает JSON в out. Текст ошибок не содержит URL
// с пользовательским запросом и секретов.
func (c *Client) doJSON(ctx context.Context, endpoint string, q url.Values, out any) error {
	if c.proxyErr != nil {
		return c.proxyErr
	}
	fullURL := endpoint
	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
		if err != nil {
			return fmt.Errorf("kufar: не удалось создать запрос: %w", err)
		}
		req.Header.Set("User-Agent", browserUserAgent)
		req.Header.Set("Accept-Language", "ru")
		req.Header.Set("Accept", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if attempt == maxAttempts-1 {
				return fmt.Errorf("%w: %w", errTransport, unwrapURLError(err))
			}
			if err := c.sleepContext(ctx, backoffDelay(attempt)); err != nil {
				return err
			}
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			decodeErr := func() error {
				defer resp.Body.Close()
				decoder := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes))
				return decoder.Decode(out)
			}()
			if decodeErr != nil {
				return fmt.Errorf("kufar: некорректный ответ API: %w", decodeErr)
			}
			return nil
		}

		status := resp.StatusCode
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()

		retryable := status == http.StatusTooManyRequests || status >= 500
		if !retryable {
			return &HTTPError{Status: status}
		}
		if attempt == maxAttempts-1 {
			return &HTTPError{Status: status, Attempts: maxAttempts}
		}
		delay := backoffDelay(attempt)
		if status == http.StatusTooManyRequests && retryAfter > 0 {
			delay = retryAfter
		}
		if err := c.sleepContext(ctx, delay); err != nil {
			return err
		}
	}
	return errors.New("kufar: исчерпаны попытки запроса")
}

// wait соблюдает минимальный интервал между любыми запросами к Kufar.
func (c *Client) wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if !c.lastRequest.IsZero() {
		if wait := c.minInterval - c.now().Sub(c.lastRequest); wait > 0 {
			if err := c.sleepContext(ctx, wait); err != nil {
				return err
			}
		}
	}
	c.lastRequest = c.now()
	return nil
}

func (c *Client) sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.interruptibleSleep {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	} else {
		c.sleep(d)
	}
	return ctx.Err()
}

// backoffDelay возвращает экспоненциальную паузу 1s, 2s, ... со случайной добавкой.
func backoffDelay(attempt int) time.Duration {
	base := time.Second << uint(attempt)
	jitter := time.Duration(rand.Int64N(int64(maxBackoffJitter) + 1))
	return base + jitter
}

// parseRetryAfter разбирает Retry-After в секундах или HTTP-дате.
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		d := time.Duration(seconds) * time.Second
		if d > maxRetryAfter {
			return maxRetryAfter
		}
		return d
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := time.Until(when); d > 0 {
			if d > maxRetryAfter {
				return maxRetryAfter
			}
			return d
		}
	}
	return 0
}

// unwrapURLError убирает URL с пользовательским запросом из текста ошибки.
func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

// HTTPError сохраняет код ответа без URL и поисковых фраз.
type HTTPError struct {
	Status   int
	Attempts int
}

func (e *HTTPError) Error() string {
	if e.Attempts > 1 {
		return fmt.Sprintf("kufar: HTTP %d после %d попыток", e.Status, e.Attempts)
	}
	return fmt.Sprintf("kufar: HTTP %d", e.Status)
}

var errTransport = errors.New("kufar: запрос не выполнен")

// IsOutage отделяет недоступность сервиса от ошибок конкретного запроса.
func IsOutage(err error) bool {
	var h *HTTPError
	if errors.As(err, &h) {
		return h.Status == http.StatusForbidden || h.Status == http.StatusTooManyRequests || h.Status >= 500
	}
	return errors.Is(err, errTransport)
}
