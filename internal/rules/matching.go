// Package rules содержит сопоставление объявлений с правилами, построение
// запросов к Kufar и валидацию правил.
package rules

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

// NormalizeText приводит текст к Unicode NFC, нижнему регистру, обрезает края
// и схлопывает последовательности пробельных символов в один пробел.
func NormalizeText(s string) string {
	lower := strings.ToLower(norm.NFC.String(strings.TrimSpace(s)))
	var b strings.Builder
	b.Grow(len(lower))
	space := false
	for _, r := range lower {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// isWordRune сообщает, является ли руна буквой или цифрой для целей
// проверки границ слова.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// MatchKeyword ищет ключевое слово в тексте как регистронезависимую
// подстроку-литерал (без regex). Если слово начинается или заканчивается
// буквой/цифрой, соседняя руна с этой стороны также не должна быть
// буквой или цифрой. Пробелы нормализуются с обеих сторон.
func MatchKeyword(text, keyword string) bool {
	needle := NormalizeText(keyword)
	if needle == "" {
		return false
	}
	haystack := NormalizeText(text)
	if haystack == "" {
		return false
	}

	h := []rune(haystack)
	n := []rune(needle)
	if len(n) > len(h) {
		return false
	}

	checkLeft := isWordRune(n[0])
	checkRight := isWordRune(n[len(n)-1])

	for i := 0; i+len(n) <= len(h); i++ {
		match := true
		for j := range n {
			if h[i+j] != n[j] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if checkLeft && i > 0 && isWordRune(h[i-1]) {
			continue
		}
		if checkRight && i+len(n) < len(h) && isWordRune(h[i+len(n)]) {
			continue
		}
		return true
	}
	return false
}

// Matches проверяет объявление на соответствие правилу: сначала includes
// (OR, пустой список пропускает все), затем excludes (любое совпадение
// отбрасывает). При match_in=="title" учитывается только Subject, иначе
// Subject и Body.
func Matches(rule model.Rule, ad kufar.Ad) bool {
	text := ad.Subject
	if rule.MatchIn != "title" {
		text = ad.Subject + " " + ad.Body
	}

	if len(rule.IncludeAny) > 0 {
		matched := false
		for _, keyword := range rule.IncludeAny {
			if MatchKeyword(text, keyword) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	for _, keyword := range rule.ExcludeAny {
		if MatchKeyword(text, keyword) {
			return false
		}
	}
	return true
}
