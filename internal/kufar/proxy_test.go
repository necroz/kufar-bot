package kufar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWithProxyURLRoutesRequestsThroughProxy(t *testing.T) {
	fixture := readSearchFixture(t)
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/search-api/v2/search/rendered-paginated") {
			t.Errorf("proxy получил неожиданный путь: %q", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer proxy.Close()

	clk := newFakeClock()
	c := NewClient("http://api.kufar.invalid", 0,
		WithClock(clk.now, clk.sleep),
		WithProxyURL(proxy.URL),
	)
	resp, err := c.Search(context.Background(), SearchRequest{Query: "Keenetic"})
	if err != nil {
		t.Fatalf("Search через прокси: %v", err)
	}
	if proxied.Load() != 1 {
		t.Fatalf("запросов через прокси = %d, ожидался 1", proxied.Load())
	}
	if len(resp.Ads) == 0 {
		t.Fatal("ответ через прокси не разобран")
	}
}

func TestParseSearchResponseWithArrayParam(t *testing.T) {
	payload := []byte(`{"ads":[{"ad_id":1,"subject":"Keenetic","price_byn":"30000","price_usd":"100","list_time":"2026-12-23T10:00:00Z","ad_link":"https://www.kufar.by/item/1","ad_parameters":[{"p":"region","v":"2","vl":["Гомельская область"]},{"p":"area","v":"5","vl":["Гомель"]},{"p":"condition","v":"1","vl":["Б/у"]}]}],"total":1}`)
	var raw searchAPIResponse
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("JSON с vl-массивом не разобран: %v", err)
	}
	resp, err := parseSearchResponse(raw)
	if err != nil || len(resp.Ads) != 1 {
		t.Fatalf("parseSearchResponse: ads=%d err=%v", len(resp.Ads), err)
	}
	ad := resp.Ads[0]
	if ad.Region != "Гомельская область" || ad.City != "Гомель" || ad.Condition != "Б/у" {
		t.Fatalf("параметры vl-массива разобраны неверно: %+v", ad)
	}
}

func TestWithProxyURLRejectsBadURLWithoutLeakingCredentials(t *testing.T) {
	c := NewClient("https://api.kufar.by", 0, WithProxyURL("://user:secret-proxy-pass@bad"))
	_, err := c.Search(context.Background(), SearchRequest{Query: "x"})
	if err == nil {
		t.Fatal("ожидалась ошибка некорректного прокси")
	}
	if strings.Contains(err.Error(), "secret-proxy-pass") {
		t.Fatalf("ошибка содержит пароль прокси: %v", err)
	}
}
