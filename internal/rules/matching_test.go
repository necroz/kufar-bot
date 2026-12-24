package rules

import (
	"testing"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestNormalizeText(t *testing.T) {
	got := NormalizeText("  Keenetic\t Giga\n  KN-1010  ")
	want := "keenetic giga kn-1010"
	if got != want {
		t.Fatalf("NormalizeText() = %q, ожидалось %q", got, want)
	}
}

func TestMatchKeywordNFCNormalization(t *testing.T) {
	// Разложенная кириллица «и + комбинируемая кратка» должна совпадать с «й».
	decomposed := "роутер и\u0306"
	if !MatchKeyword(decomposed, "й") {
		t.Fatal("ожидалось совпадение после NFC-нормализации текста")
	}
	decomposedKeyword := "и\u0306"
	if !MatchKeyword("й", decomposedKeyword) {
		t.Fatal("ожидалось совпадение после NFC-нормализации ключевого слова")
	}
}

func TestMatchKeywordBoundariesAndLiterals(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		keyword string
		want    bool
	}{
		{"модель в скобках", "Keenetic Giga (KN-1010)", "1010", true},
		{"цифры продолжаются", "Keenetic 10100", "1010", false},
		{"регистр кириллицы", "РОУТЕР для дома", "роутер", true},
		{"фраза с пробелами", "лот, не  работает!!", "не работает", true},
		{"граница буквами", "abc1010", "1010", false},
		{"граница буквами справа", "1010abc", "1010", false},
		{"regex-символы как литерал", "продам a+b(c)? дёшево", "a+b(c)?", true},
		{"regex-символы не как regex", "aabcc?", "a+b(c)?", false},
		{"html-тег без паники", "тег <b> внутри", "<b>", true},
		{"html-тег отсутствует", "обычный текст", "<b>", false},
		{"эмодзи в тексте", "модель 1010🔥 новая", "1010", true},
		{"эмодзи в ключевом слове", "модель 1010🔥 новая", "1010🔥", true},
		{"эмодзи в ключевом слове без совпадения", "модель 1010 новая", "1010🔥", false},
		{"пустое слово", "любой текст", "   ", false},
		{"пустой текст", "", "1010", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchKeyword(tc.text, tc.keyword); got != tc.want {
				t.Fatalf("MatchKeyword(%q, %q) = %v, ожидалось %v", tc.text, tc.keyword, got, tc.want)
			}
		})
	}
}

func TestMatchesIncludeExcludeAndMatchIn(t *testing.T) {
	ad := func(subject, body string) kufar.Ad {
		return kufar.Ad{Subject: subject, Body: body}
	}

	t.Run("include OR проходит по любому слову", func(t *testing.T) {
		r := model.Rule{IncludeAny: []string{"1010", "1810"}}
		if !Matches(r, ad("Keenetic Giga KN-1010", "")) {
			t.Fatal("ожидалось совпадение по 1010")
		}
		if !Matches(r, ad("Keenetic Ultra 1810", "")) {
			t.Fatal("ожидалось совпадение по 1810")
		}
		if Matches(r, ad("Keenetic Peak 1600", "")) {
			t.Fatal("не ожидалось совпадение")
		}
	})

	t.Run("пустой include пропускает все", func(t *testing.T) {
		if !Matches(model.Rule{}, ad("любое объявление", "описание")) {
			t.Fatal("пустой include должен пропускать объявления")
		}
	})

	t.Run("exclude отбрасывает при любом совпадении", func(t *testing.T) {
		r := model.Rule{
			IncludeAny: []string{"1010", "1810"},
			ExcludeAny: []string{"коробка", "нерабочий"},
		}
		if Matches(r, ad("Keenetic 1010", "есть коробка")) {
			t.Fatal("exclude должен отбрасывать объявление")
		}
		if Matches(r, ad("Keenetic 1010", "нерабочий, на запчасти")) {
			t.Fatal("exclude должен отбрасывать по второму слову")
		}
		if !Matches(r, ad("Keenetic 1010", "всё работает")) {
			t.Fatal("объявление без исключений должно проходить")
		}
	})

	t.Run("match_in=title_body смотрит заголовок и тело", func(t *testing.T) {
		r := model.Rule{IncludeAny: []string{"роутер"}}
		if !Matches(r, ad("Keenetic 1010", "роутер в отличном состоянии")) {
			t.Fatal("по умолчанию тело должно учитываться")
		}
	})

	t.Run("match_in=title не смотрит тело", func(t *testing.T) {
		r := model.Rule{
			IncludeAny: []string{"1010"},
			ExcludeAny: []string{"коробка"},
			MatchIn:    "title",
		}
		if !Matches(r, ad("Keenetic 1010", "коробка в комплекте")) {
			t.Fatal("при match_in=title тело не должно влиять на exclude")
		}
		r2 := model.Rule{
			IncludeAny: []string{"роутер"},
			MatchIn:    "title",
		}
		if Matches(r2, ad("Keenetic 1010", "роутер в описании")) {
			t.Fatal("при match_in=title include не должен искаться в теле")
		}
	})
}
