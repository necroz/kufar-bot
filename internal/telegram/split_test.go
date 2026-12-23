package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func strippedHTML(t *testing.T, s string) string {
	t.Helper()
	var sb strings.Builder
	stack := make([]string, 0)
	for _, tok := range tokenizeHTML(s) {
		switch tok.kind {
		case htmlTokenOpen:
			if !tok.selfClosing {
				stack = append(stack, tok.tagName)
			}
		case htmlTokenClose:
			if len(stack) == 0 || stack[len(stack)-1] != tok.tagName {
				t.Fatalf("несбалансированный HTML в части %q: стек=%v тег=%q", s, stack, tok.text)
			}
			stack = stack[:len(stack)-1]
		default:
			sb.WriteString(tok.text)
		}
	}
	if len(stack) != 0 {
		t.Fatalf("незакрытые теги в части %q: %v", s, stack)
	}
	return sb.String()
}

func TestSplitHTMLMessageKeepsTagsBalancedAndContent(t *testing.T) {
	text := `<b><a href="https://www.kufar.by/item/1?a=1&amp;b=2">` +
		strings.Repeat("ж", 200) + " &amp; " + strings.Repeat("я", 100) +
		`</a></b>`
	const limit = 160
	parts := splitHTMLMessage(text, limit)
	if len(parts) < 2 {
		t.Fatalf("ожидалось несколько частей, получено %d: %q", len(parts), parts)
	}

	var plain strings.Builder
	for i, part := range parts {
		if n := utf8.RuneCountInString(part); n > limit {
			t.Fatalf("часть %d длиной %d > %d: %q", i, n, limit, part)
		}
		plain.WriteString(strippedHTML(t, part))
	}
	if got, want := plain.String(), strippedHTML(t, text); got != want {
		t.Fatalf("текст частей %q, ожидался %q", got, want)
	}
	for i, part := range parts {
		if !strings.Contains(part, "<a href=") {
			t.Fatalf("часть %d не восстановила открытый тег <a>: %q", i, part)
		}
	}
}

func TestSplitHTMLMessagePrefersLineBoundaries(t *testing.T) {
	var sb strings.Builder
	lines := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		line := "Строка-" + string(rune('0'+i)) + " " + strings.Repeat("x", 18)
		lines = append(lines, line)
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(line)
	}
	const limit = 70
	parts := splitHTMLMessage(sb.String(), limit)
	if len(parts) < 2 {
		t.Fatalf("ожидалось несколько частей, получено %d: %q", len(parts), parts)
	}
	for i, part := range parts {
		if n := utf8.RuneCountInString(part); n > limit {
			t.Fatalf("часть %d длиной %d > %d", i, n, limit)
		}
		if i < len(parts)-1 && !strings.HasSuffix(part, "\n") {
			t.Fatalf("часть %d разорвала строку, а не границу строки: %q", i, part)
		}
	}
	joined := strings.Join(parts, "")
	for _, line := range lines {
		if !strings.Contains(joined, line) {
			t.Fatalf("строка %q не доставлена целиком: %q", line, joined)
		}
	}
}
