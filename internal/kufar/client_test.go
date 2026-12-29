package kufar

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock возвращает управляемые now/sleep и накапливает запрошенные паузы.
type fakeClock struct {
	current time.Time
	sleeps  []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{current: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) now() time.Time {
	return f.current
}

func (f *fakeClock) sleep(d time.Duration) {
	f.sleeps = append(f.sleeps, d)
	f.current = f.current.Add(d)
}

func (f *fakeClock) totalSleep() time.Duration {
	var total time.Duration
	for _, d := range f.sleeps {
		total += d
	}
	return total
}

func readSearchFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/search_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSearchRequestParams(t *testing.T) {
	fixture := readSearchFixture(t)
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search-api/v2/search/rendered-paginated" {
			t.Errorf("путь = %q", r.URL.Path)
		}
		gotQuery = map[string]string{}
		for k, vals := range r.URL.Query() {
			gotQuery[k] = vals[0]
		}
		if r.Header.Get("Accept-Language") != "ru" {
			t.Errorf("Accept-Language = %q", r.Header.Get("Accept-Language"))
		}
		if r.Header.Get("User-Agent") == "" || r.Header.Get("User-Agent") == "Go-http-client/1.1" {
			t.Errorf("User-Agent не браузерный: %q", r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	minPrice := int64(0)
	maxPrice := int64(30000)
	_, err := c.Search(context.Background(), SearchRequest{
		Query:           "Keenetic",
		Category:        "16070",
		Region:          intPtr(2),
		Areas:           []int{5, 6},
		PriceMinKopecks: &minPrice,
		PriceMaxKopecks: &maxPrice,
		Condition:       "used",
		Seller:          "private",
		PhotoOnly:       true,
		KufarDelivery:   true,
		Exchange:        true,
		Sort:            "lst.d",
		Size:            50,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"query": "Keenetic",
		"cat":   "16070",
		"rgn":   "2",
		"ar":    "v.or:5,6",
		"prc":   "r:0,30000",
		"cnd":   "1",
		"cmp":   "0",
		"oph":   "1",
		"dle":   "1",
		"pse":   "1",
		"sort":  "lst.d",
		"size":  "50",
		"lang":  "ru",
	}
	for k, v := range want {
		if gotQuery[k] != v {
			t.Errorf("параметр %s = %q, ожидалось %q", k, gotQuery[k], v)
		}
	}
	if _, ok := gotQuery["cursor"]; ok {
		t.Errorf("cursor не должен отправляться при пустом значении")
	}
}

func TestSearchRequestPriceEdgeCases(t *testing.T) {
	fixture := readSearchFixture(t)
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = map[string]string{}
		for k, vals := range r.URL.Query() {
			gotQuery[k] = vals[0]
		}
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))

	maxPrice := int64(30000)
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic", PriceMaxKopecks: &maxPrice}); err != nil {
		t.Fatal(err)
	}
	if gotQuery["prc"] != "r:0,30000" {
		t.Errorf("prc при только max = %q", gotQuery["prc"])
	}
	if gotQuery["sort"] != "lst.d" || gotQuery["size"] != "50" || gotQuery["lang"] != "ru" {
		t.Errorf("значения по умолчанию: sort=%q size=%q lang=%q", gotQuery["sort"], gotQuery["size"], gotQuery["lang"])
	}
	if _, ok := gotQuery["cat"]; ok {
		t.Errorf("cat не должен отправляться при пустом значении")
	}

	minPrice := int64(10000)
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic", PriceMinKopecks: &minPrice}); err != nil {
		t.Fatal(err)
	}
	if gotQuery["prc"] != "r:10000,1000000000" {
		t.Errorf("prc при только min = %q", gotQuery["prc"])
	}

	if _, err := c.Search(context.Background(), SearchRequest{
		Query:     "Keenetic",
		Seller:    "company",
		Condition: "new",
		Cursor:    "abc",
	}); err != nil {
		t.Fatal(err)
	}
	if gotQuery["cmp"] != "1" || gotQuery["cnd"] != "2" || gotQuery["cursor"] != "abc" {
		t.Errorf("cmp=%q cnd=%q cursor=%q", gotQuery["cmp"], gotQuery["cnd"], gotQuery["cursor"])
	}
	if _, ok := gotQuery["prc"]; ok {
		t.Errorf("prc не должен отправляться без границ цены")
	}
}

func TestSearchParsesFixture(t *testing.T) {
	fixture := readSearchFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	resp, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Total != 88 {
		t.Errorf("Total = %d", resp.Total)
	}
	if resp.NextCursor != "eyJ0IjoiYWJzIiwiZiI6dHJ1ZSwicCI6MiwicGl0IjoiMjk5NjcyMjQifQ==" {
		t.Errorf("NextCursor = %q", resp.NextCursor)
	}
	if len(resp.Ads) != 2 {
		t.Fatalf("лен ads = %d", len(resp.Ads))
	}
	ad := resp.Ads[0]
	if ad.ID != 1102362104 {
		t.Errorf("ID = %d", ad.ID)
	}
	if ad.Subject != "Wi-Fi роутер Keenetic Giga" {
		t.Errorf("Subject = %q", ad.Subject)
	}
	if ad.Body != "Роутер в отличном состоянии, полный комплект." {
		t.Errorf("Body = %q", ad.Body)
	}
	if ad.PriceKopecks != 25000 || ad.PriceUSD != 850 {
		t.Errorf("цены = %d/%d", ad.PriceKopecks, ad.PriceUSD)
	}
	wantTime := time.Date(2026, 12, 23, 11, 9, 38, 0, time.UTC)
	if !ad.ListTime.Equal(wantTime) {
		t.Errorf("ListTime = %v", ad.ListTime)
	}
	if ad.URL != "https://www.kufar.by/item/1102362104" {
		t.Errorf("URL = %q", ad.URL)
	}
	if ad.CompanyAd {
		t.Errorf("CompanyAd должен быть false")
	}
	if ad.Category != "16070" {
		t.Errorf("Category = %q", ad.Category)
	}
	if ad.Region != "Гомельская область" || ad.City != "Гомель" || ad.Condition != "Б/у" {
		t.Errorf("ad_parameters: region=%q city=%q condition=%q", ad.Region, ad.City, ad.Condition)
	}
	wantImages := []string{
		"https://rms.kufar.by/v1/gallery/adim1/41297192-2f00-41c6-992a-4a5d06552084.jpg",
		"https://yams.kufar.by/api/v1/kufar-ads/images/12/1234567890.jpg?rule=gallery",
	}
	if len(ad.Images) != len(wantImages) {
		t.Fatalf("Images = %v", ad.Images)
	}
	for i := range wantImages {
		if ad.Images[i] != wantImages[i] {
			t.Errorf("Images[%d] = %q, ожидалось %q", i, ad.Images[i], wantImages[i])
		}
	}

	ad2 := resp.Ads[1]
	if ad2.Body != "Короткое описание Keenetic Lite" {
		t.Errorf("Body из body_short = %q", ad2.Body)
	}
	if !ad2.CompanyAd || ad2.Region != "Минск" || ad2.City != "Московский" || ad2.Condition != "Новое" {
		t.Errorf("второе объявление: %+v", ad2)
	}
	if len(ad2.Images) != 1 || ad2.Images[0] != "https://rms.kufar.by/v1/gallery/adim1/another.jpg" {
		t.Errorf("Images второго = %v", ad2.Images)
	}
}

func TestSearchRetries429WithRetryAfter(t *testing.T) {
	fixture := readSearchFixture(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"}); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("запросов = %d, ожидалось 2", calls)
	}
	found2s := false
	for _, d := range clk.sleeps {
		if d == 2*time.Second {
			found2s = true
		}
	}
	if !found2s {
		t.Fatalf("fake sleep не получил 2s: %v", clk.sleeps)
	}
}

func TestSearchFailsAfterThreeAttempts(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	_, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"})
	if err == nil {
		t.Fatal("ожидалась ошибка после 3 попыток")
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("попыток = %d, ожидалось 3", calls)
	}
	if len(clk.sleeps) != 2 {
		t.Fatalf("пауз между попытками = %d, ожидалось 2: %v", len(clk.sleeps), clk.sleeps)
	}
	if clk.sleeps[0] < time.Second || clk.sleeps[0] > 1500*time.Millisecond {
		t.Errorf("первая пауза = %v", clk.sleeps[0])
	}
	if clk.sleeps[1] < 2*time.Second || clk.sleeps[1] > 2500*time.Millisecond {
		t.Errorf("вторая пауза = %v", clk.sleeps[1])
	}
}

func TestRetryAfterCapped(t *testing.T) {
	fixture := readSearchFixture(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"}); err != nil {
		t.Fatal(err)
	}
	if len(clk.sleeps) != 1 {
		t.Fatalf("паузы = %v, ожидалась одна", clk.sleeps)
	}
	if clk.sleeps[0] != maxRetryAfter {
		t.Fatalf("пауза Retry-After = %v, ожидалось ограничение %v", clk.sleeps[0], maxRetryAfter)
	}
}

func TestSleepContextRechecksAfterCustomSleep(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := newFakeClock()
	sleep := func(d time.Duration) {
		clk.sleeps = append(clk.sleeps, d)
		cancel()
	}
	c := NewClient(srv.URL, 0, WithClock(clk.now, sleep))
	_, err := c.Search(ctx, SearchRequest{Query: "Keenetic"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ошибка = %v, ожидалось context.Canceled", err)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("запросов = %d, ожидался 1 после отмены во время паузы", calls)
	}
}

func TestSleepInterruptedByContextCancel(t *testing.T) {
	handled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case handled <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewClient(srv.URL, 0)
	done := make(chan error, 1)
	go func() {
		_, err := c.Search(ctx, SearchRequest{Query: "Keenetic"})
		done <- err
	}()
	select {
	case <-handled:
	case <-time.After(time.Second):
		t.Fatal("сервер не получил запрос")
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	start := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ошибка = %v, ожидалось context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("отмена заняла %v, ожидалось быстрое прерывание паузы", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Search не прервался после отмены контекста")
	}
}

func TestClientRateLimiterSpacesRequests(t *testing.T) {
	fixture := readSearchFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"}); err != nil {
		t.Fatal(err)
	}
	before := clk.totalSleep()
	if _, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"}); err != nil {
		t.Fatal(err)
	}
	after := clk.totalSleep()
	if after-before < 400*time.Millisecond {
		t.Fatalf("между запросами пауза %v, ожидалось >= 400ms", after-before)
	}
}

func TestNewClientClampsMinInterval(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{0, 400 * time.Millisecond},
		{-time.Second, 400 * time.Millisecond},
		{100 * time.Millisecond, 400 * time.Millisecond},
		{399 * time.Millisecond, 400 * time.Millisecond},
		{400 * time.Millisecond, 400 * time.Millisecond},
		{time.Second, time.Second},
	}
	for _, tc := range cases {
		c := NewClient("https://api.kufar.by", tc.in)
		if c.minInterval != tc.want {
			t.Errorf("NewClient(minInterval=%v).minInterval = %v, ожидалось %v", tc.in, c.minInterval, tc.want)
		}
	}
}

func TestNewClientDefaultTimeout(t *testing.T) {
	c := NewClient("https://api.kufar.by", time.Second)
	if c.httpClient.Timeout != 15*time.Second {
		t.Fatalf("таймаут = %v, ожидалось 15s", c.httpClient.Timeout)
	}
}

func TestCategoriesCached(t *testing.T) {
	const catJSON = `{
	  "categories": [
	    {"id": "16000", "name": "Компьютерная техника", "name_ru": "Компьютерная техника", "subcategories": [
	      {"id": "16070", "parent": "16000", "name": "Сетевое оборудование", "name_ru": "Сетевое оборудование"},
	      {"id": "16040", "parent": "16000", "name": "Ноутбуки", "name_ru": "Ноутбуки"}
	    ]},
	    {"id": "17000", "name": "Телефоны и планшеты", "name_ru": "Телефоны и планшеты"}
	  ]
	}`
	var calls int32
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(catJSON))
	}))
	defer srv.Close()

	clk := newFakeClock()
	c := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
	first, err := c.Categories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Categories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/category-tree/v1/category_tree" {
		t.Errorf("путь = %q", gotPath)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("HTTP-запросов = %d, ожидалось 1", calls)
	}
	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("категорий = %d/%d, ожидалось 4", len(first), len(second))
	}
	found := false
	for _, cat := range first {
		if cat.ID == "16070" {
			found = true
			if cat.Name != "Сетевое оборудование" || cat.ParentName != "Компьютерная техника" {
				t.Errorf("категория 16070 = %+v", cat)
			}
		}
	}
	if !found {
		t.Fatalf("категория 16070 не найдена: %+v", first)
	}
	if first[0].ID != "16000" || first[0].ParentName != "" {
		t.Errorf("корневая категория = %+v", first[0])
	}
}

func intPtr(v int) *int { return &v }

func TestSearchOutageClassification(t *testing.T) {
	for status, want := range map[int]bool{400: false, 404: false, 403: true, 429: true, 503: true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		clk := newFakeClock()
		client := NewClient(srv.URL, 0, WithClock(clk.now, clk.sleep))
		_, err := client.Search(context.Background(), SearchRequest{Query: "test"})
		srv.Close()
		var h *HTTPError
		if !errors.As(err, &h) || h.Status != status || IsOutage(err) != want {
			t.Errorf("%d: %v", status, err)
		}
	}
}
