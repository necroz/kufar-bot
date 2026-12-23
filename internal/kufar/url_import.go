package kufar

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ParsedFilters — фильтры правила, извлечённые из ссылки поиска Kufar.
type ParsedFilters struct {
	Queries         []string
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
}

// UnsupportedParamsError сообщает о параметрах query-строки, которые
// импорт ссылки не поддерживает.
type UnsupportedParamsError struct {
	Params []string
}

// Error возвращает текст ошибки со списком неподдерживаемых параметров.
func (e *UnsupportedParamsError) Error() string {
	if e == nil || len(e.Params) == 0 {
		return "неподдерживаемые параметры ссылки"
	}
	return "неподдерживаемые параметры ссылки: " + strings.Join(e.Params, ", ")
}

// allowedSearchHosts — точный список доменов Kufar, ссылки с которых
// разрешено импортировать. Поддомены и суффиксы не допускаются.
var allowedSearchHosts = map[string]struct{}{
	"www.kufar.by":  {},
	"auto.kufar.by": {},
	"re.kufar.by":   {},
}

// ParseSearchURL разбирает ссылку поиска Kufar в фильтры правила.
// Функция не выполняет сетевых запросов: проверяется только сам URL и его
// query-строка. Неизвестные параметры возвращаются в UnsupportedParamsError.
func ParseSearchURL(raw string) (ParsedFilters, error) {
	var parsed ParsedFilters

	u, err := url.Parse(raw)
	if err != nil {
		return parsed, fmt.Errorf("некорректная ссылка: %w", err)
	}
	if u.Scheme != "https" {
		return parsed, fmt.Errorf("поддерживаются только https-ссылки")
	}
	if u.User != nil {
		return parsed, fmt.Errorf("ссылка не должна содержать логин или пароль")
	}
	if u.Port() != "" {
		return parsed, fmt.Errorf("ссылка не должна содержать порт")
	}
	host := strings.ToLower(u.Hostname())
	if _, ok := allowedSearchHosts[host]; !ok {
		return parsed, fmt.Errorf("ссылка должна вести на www.kufar.by, auto.kufar.by или re.kufar.by")
	}
	if err := validateSearchPath(u.Path); err != nil {
		return parsed, err
	}

	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return parsed, fmt.Errorf("некорректная query-строка: %w", err)
	}

	var unsupported []string
	for key := range values {
		if isSupportedParam(key) || isBenignParam(key) {
			continue
		}
		unsupported = append(unsupported, key)
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		return parsed, &UnsupportedParamsError{Params: unsupported}
	}

	for _, value := range values["query"] {
		if q := strings.TrimSpace(value); q != "" {
			parsed.Queries = append(parsed.Queries, q)
		}
	}
	if value := values.Get("cat"); strings.TrimSpace(value) != "" {
		parsed.Category = strings.TrimSpace(value)
	}
	if values.Has("rgn") {
		id, err := parsePositiveInt(values.Get("rgn"))
		if err != nil {
			return parsed, fmt.Errorf("некорректный параметр rgn: %w", err)
		}
		parsed.Region = &id
	}
	if values.Has("ar") {
		areas, err := parseAreas(values["ar"])
		if err != nil {
			return parsed, err
		}
		parsed.Areas = areas
	}
	if values.Has("prc") {
		minPrice, maxPrice, err := parsePriceRange(values.Get("prc"))
		if err != nil {
			return parsed, err
		}
		parsed.PriceMinKopecks = minPrice
		parsed.PriceMaxKopecks = maxPrice
	}
	if values.Has("cnd") {
		switch values.Get("cnd") {
		case "1":
			parsed.Condition = "used"
		case "2":
			parsed.Condition = "new"
		default:
			return parsed, fmt.Errorf("некорректный параметр cnd: %q", values.Get("cnd"))
		}
	}
	if values.Has("cmp") {
		switch values.Get("cmp") {
		case "0":
			parsed.Seller = "private"
		case "1":
			parsed.Seller = "company"
		default:
			return parsed, fmt.Errorf("некорректный параметр cmp: %q", values.Get("cmp"))
		}
	}
	if parsed.PhotoOnly, err = parseBoolFlag(values, "oph"); err != nil {
		return parsed, err
	}
	if parsed.KufarDelivery, err = parseBoolFlag(values, "dle"); err != nil {
		return parsed, err
	}
	if parsed.Exchange, err = parseBoolFlag(values, "pse"); err != nil {
		return parsed, err
	}

	return parsed, nil
}

// validateSearchPath допускает только /l, /l/ и пустые сегменты после /l/.
// Любой непустой сегмент означает фильтры в пути, которые в v1 не разбираются.
func validateSearchPath(path string) error {
	if path == "/l" || path == "/l/" {
		return nil
	}
	if !strings.HasPrefix(path, "/l/") {
		return fmt.Errorf("ссылка должна иметь путь /l или /l/")
	}
	rest := path[len("/l/"):]
	if strings.Trim(rest, "/") != "" {
		return fmt.Errorf("фильтры в пути ссылки не поддерживаются; создайте правило через /add")
	}
	return nil
}

// isSupportedParam сообщает, переносится ли параметр в правило.
func isSupportedParam(key string) bool {
	switch key {
	case "query", "cat", "rgn", "ar", "prc", "cnd", "cmp", "oph", "dle", "pse":
		return true
	default:
		return false
	}
}

// isBenignParam распознаёт служебные и трекинговые параметры, которые
// молча игнорируются при импорте ссылки.
func isBenignParam(key string) bool {
	switch key {
	case "sort", "size", "page", "cursor", "lang",
		"srsltid", "gclid", "yclid", "fbclid", "other_stat", "rank":
		return true
	}
	return strings.HasPrefix(key, "utm_") ||
		strings.HasPrefix(key, "pls_") ||
		strings.HasPrefix(key, "mc_")
}

// parsePositiveInt разбирает положительный целочисленный ID.
func parsePositiveInt(raw string) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("ожидается положительное целое число, получено %q", raw)
	}
	return value, nil
}

// parseAreas разбирает ar в форматах "5" и "v.or:5,6".
func parseAreas(values []string) ([]int, error) {
	var areas []int
	for _, value := range values {
		value = strings.TrimSpace(value)
		value = strings.TrimPrefix(value, "v.or:")
		if value == "" {
			return nil, fmt.Errorf("пустой параметр ar")
		}
		for _, part := range strings.Split(value, ",") {
			id, err := parsePositiveInt(part)
			if err != nil {
				return nil, fmt.Errorf("некорректный параметр ar: %w", err)
			}
			areas = append(areas, id)
		}
	}
	return areas, nil
}

// parsePriceRange разбирает prc=r:<min>,<max> в копейки. Нулевая граница
// означает отсутствие ограничения и не сохраняется.
func parsePriceRange(raw string) (*int64, *int64, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "r:") {
		return nil, nil, fmt.Errorf("некорректный параметр prc: %q", raw)
	}
	parts := strings.Split(raw[len("r:"):], ",")
	if len(parts) != 2 {
		return nil, nil, fmt.Errorf("некорректный параметр prc: %q", raw)
	}
	minPrice, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || minPrice < 0 {
		return nil, nil, fmt.Errorf("некорректная нижняя граница prc: %q", raw)
	}
	maxPrice, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || maxPrice < 0 {
		return nil, nil, fmt.Errorf("некорректная верхняя граница prc: %q", raw)
	}
	var minPtr, maxPtr *int64
	if minPrice > 0 {
		minPtr = &minPrice
	}
	if maxPrice > 0 {
		maxPtr = &maxPrice
	}
	return minPtr, maxPtr, nil
}

// parseBoolFlag разбирает булев флаг Kufar: 1 — включён, 0 — выключен.
func parseBoolFlag(values url.Values, key string) (bool, error) {
	if !values.Has(key) {
		return false, nil
	}
	switch values.Get(key) {
	case "1":
		return true, nil
	case "0":
		return false, nil
	default:
		return false, fmt.Errorf("некорректный параметр %s: %q", key, values.Get(key))
	}
}
