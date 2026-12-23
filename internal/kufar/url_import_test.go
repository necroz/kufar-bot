package kufar

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func intPtrForTest(v int) *int       { return &v }
func int64PtrForTest(v int64) *int64 { return &v }

func TestParseSearchURLValid(t *testing.T) {
	raw := "https://www.kufar.by/l?query=Keenetic&prc=r:0,30000&rgn=2&ar=5&cat=16070&utm_source=x&sort=lst.d&size=50"
	got, err := ParseSearchURL(raw)
	if err != nil {
		t.Fatalf("ParseSearchURL() ошибка: %v", err)
	}
	if !reflect.DeepEqual(got.Queries, []string{"Keenetic"}) {
		t.Errorf("Queries = %#v, ожидали [Keenetic]", got.Queries)
	}
	if got.Category != "16070" {
		t.Errorf("Category = %q, ожидали 16070", got.Category)
	}
	if got.Region == nil || *got.Region != 2 {
		t.Errorf("Region = %v, ожидали 2", got.Region)
	}
	if !reflect.DeepEqual(got.Areas, []int{5}) {
		t.Errorf("Areas = %#v, ожидали [5]", got.Areas)
	}
	if got.PriceMinKopecks != nil {
		t.Errorf("PriceMinKopecks = %d, ожидали nil для нижней границы 0", *got.PriceMinKopecks)
	}
	if got.PriceMaxKopecks == nil || *got.PriceMaxKopecks != 30000 {
		t.Errorf("PriceMaxKopecks = %v, ожидали 30000", got.PriceMaxKopecks)
	}
	if got.Condition != "" || got.Seller != "" {
		t.Errorf("Condition/Seller = %q/%q, ожидали пустые", got.Condition, got.Seller)
	}
	if got.PhotoOnly || got.KufarDelivery || got.Exchange {
		t.Errorf("флаги должны быть false: %+v", got)
	}
}

func TestParseSearchURLAllFiltersAndBenignParams(t *testing.T) {
	raw := "https://auto.kufar.by/l/?query=+Keenetic+1010+&cat=16070&rgn=2&ar=v.or:5,6" +
		"&prc=r:10000,30000&cnd=1&cmp=0&oph=1&dle=1&pse=1" +
		"&sort=lst.d&size=50&page=2&cursor=abc&lang=ru" +
		"&utm_source=x&utm_medium=y&srsltid=s&gclid=g&yclid=y&fbclid=f" +
		"&pls_foo=1&mc_bar=2&other_stat=3&rank=4"
	got, err := ParseSearchURL(raw)
	if err != nil {
		t.Fatalf("ParseSearchURL() ошибка: %v", err)
	}
	want := ParsedFilters{
		Queries:         []string{"Keenetic 1010"},
		Category:        "16070",
		Region:          intPtrForTest(2),
		Areas:           []int{5, 6},
		PriceMinKopecks: int64PtrForTest(10000),
		PriceMaxKopecks: int64PtrForTest(30000),
		Condition:       "used",
		Seller:          "private",
		PhotoOnly:       true,
		KufarDelivery:   true,
		Exchange:        true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseSearchURL() = %+v, ожидали %+v", got, want)
	}
}

func TestParseSearchURLSecondValuesAndHosts(t *testing.T) {
	raw := "https://re.kufar.by/l?query=router&cnd=2&cmp=1&oph=0&dle=0&pse=0"
	got, err := ParseSearchURL(raw)
	if err != nil {
		t.Fatalf("ParseSearchURL() ошибка: %v", err)
	}
	if !reflect.DeepEqual(got.Queries, []string{"router"}) {
		t.Errorf("Queries = %#v", got.Queries)
	}
	if got.Condition != "new" {
		t.Errorf("Condition = %q, ожидали new", got.Condition)
	}
	if got.Seller != "company" {
		t.Errorf("Seller = %q, ожидали company", got.Seller)
	}
	if got.PhotoOnly || got.KufarDelivery || got.Exchange {
		t.Errorf("флаги должны быть false при значении 0: %+v", got)
	}
}

func TestParseSearchURLRejects(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"http", "http://www.kufar.by/l?query=x"},
		{"чужой домен", "https://evil.com/l?query=x"},
		{"suffix домена", "https://www.kufar.by.evil.com/l?query=x"},
		{"поддомен", "https://sub.www.kufar.by/l?query=x"},
		{"без www", "https://kufar.by/l?query=x"},
		{"userinfo", "https://user:pass@www.kufar.by/l?query=x"},
		{"путь с фильтрами", "https://www.kufar.by/l/r~gomel?query=x"},
		{"корень", "https://www.kufar.by/?query=x"},
		{"другой путь", "https://www.kufar.by/search?query=x"},
		{"невалидный prc", "https://www.kufar.by/l?prc=r:a,b"},
		{"prc без префикса", "https://www.kufar.by/l?prc=0,30000"},
		{"prc без второй границы", "https://www.kufar.by/l?prc=r:100"},
		{"невалидный rgn", "https://www.kufar.by/l?rgn=abc"},
		{"невалидный ar", "https://www.kufar.by/l?ar=v.or:5,a"},
		{"невалидный cnd", "https://www.kufar.by/l?cnd=9"},
		{"невалидный cmp", "https://www.kufar.by/l?cmp=x"},
		{"невалидный флаг", "https://www.kufar.by/l?oph=yes"},
		{"невалидное экранирование", "https://www.kufar.by/l?query=%zz"},
		{"пустая строка", ""},
		{"относительная ссылка", "/l?query=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := ParseSearchURL(tc.raw); err == nil {
				t.Fatalf("ParseSearchURL(%q) вернул %+v без ошибки", tc.raw, got)
			}
		})
	}
}

func TestParseSearchURLUnsupportedParams(t *testing.T) {
	_, err := ParseSearchURL("https://www.kufar.by/l?query=x&foo=1&bar=2")
	if err == nil {
		t.Fatal("ожидали ошибку для неизвестных параметров")
	}
	var unsupported *UnsupportedParamsError
	if !errors.As(err, &unsupported) {
		t.Fatalf("тип ошибки = %T, ожидали *UnsupportedParamsError", err)
	}
	if !reflect.DeepEqual(unsupported.Params, []string{"bar", "foo"}) {
		t.Errorf("Params = %#v, ожидали [bar foo]", unsupported.Params)
	}
	msg := unsupported.Error()
	if !strings.Contains(msg, "foo") || !strings.Contains(msg, "bar") {
		t.Errorf("текст ошибки %q не содержит неизвестные параметры", msg)
	}
}
