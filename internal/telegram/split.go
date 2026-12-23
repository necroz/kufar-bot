package telegram

import (
	"strings"
	"unicode/utf8"
)

// telegramMaxMessageRunes — предел длины одного сообщения Telegram.
const telegramMaxMessageRunes = 4096

type htmlTokenKind int

const (
	htmlTokenText htmlTokenKind = iota
	htmlTokenEntity
	htmlTokenOpen
	htmlTokenClose
)

type htmlToken struct {
	text        string
	kind        htmlTokenKind
	tagName     string
	selfClosing bool
}

type htmlOpenTag struct {
	name string
	text string
}

// tokenizeHTML разбивает уже экранированный HTML на теги, сущности и
// отдельные руны, чтобы разбиение не разорвало тег или &...;.
func tokenizeHTML(s string) []htmlToken {
	tokens := make([]htmlToken, 0, len(s))
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			if rel := strings.IndexByte(s[i:], '>'); rel > 0 {
				raw := s[i : i+rel+1]
				if strings.HasPrefix(raw, "</") {
					name := strings.ToLower(strings.TrimSpace(raw[2 : len(raw)-1]))
					tokens = append(tokens, htmlToken{text: raw, kind: htmlTokenClose, tagName: name})
				} else {
					inner := strings.TrimSpace(raw[1 : len(raw)-1])
					selfClosing := strings.HasSuffix(inner, "/")
					if selfClosing {
						inner = strings.TrimSpace(strings.TrimSuffix(inner, "/"))
					}
					name := inner
					if idx := strings.IndexAny(name, " \t\r\n"); idx >= 0 {
						name = name[:idx]
					}
					tokens = append(tokens, htmlToken{
						text:        raw,
						kind:        htmlTokenOpen,
						tagName:     strings.ToLower(name),
						selfClosing: selfClosing,
					})
				}
				i += rel + 1
				continue
			}
		case '&':
			if n := htmlEntityLen(s, i); n > 0 {
				tokens = append(tokens, htmlToken{text: s[i : i+n], kind: htmlTokenEntity})
				i += n
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		tokens = append(tokens, htmlToken{text: s[i : i+size], kind: htmlTokenText})
		i += size
	}
	return tokens
}

// htmlEntityLen возвращает длину сущности вида &amp; или &#39; в s[i:].
func htmlEntityLen(s string, i int) int {
	j := i + 1
	for j < len(s) && j-i < 12 {
		c := s[j]
		if c == ';' {
			if j == i+1 {
				return 0
			}
			return j - i + 1
		}
		if c == '#' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			j++
			continue
		}
		return 0
	}
	return 0
}

func applyHTMLToken(stack []htmlOpenTag, t htmlToken) []htmlOpenTag {
	switch t.kind {
	case htmlTokenOpen:
		if !t.selfClosing && t.tagName != "" {
			return append(stack, htmlOpenTag{name: t.tagName, text: t.text})
		}
	case htmlTokenClose:
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].name == t.tagName {
				return stack[:i]
			}
		}
	}
	return stack
}

func closingHTMLTags(stack []htmlOpenTag) string {
	if len(stack) == 0 {
		return ""
	}
	var sb strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		sb.WriteString("</")
		sb.WriteString(stack[i].name)
		sb.WriteByte('>')
	}
	return sb.String()
}

func openingHTMLTags(stack []htmlOpenTag) string {
	if len(stack) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, tag := range stack {
		sb.WriteString(tag.text)
	}
	return sb.String()
}

// splitHTMLMessage разбивает HTML-сообщение на части не длиннее limit рун.
// Предпочитает границы строк/слов, не разрывает теги и HTML-сущности, а при
// разбиении внутри открытого тега закрывает его в конце части и открывает
// заново в начале следующей, сохраняя валидность HTML Telegram.
func splitHTMLMessage(text string, limit int) []string {
	if limit <= 0 {
		limit = telegramMaxMessageRunes
	}
	if text == "" {
		return []string{""}
	}
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}

	tokens := tokenizeHTML(text)
	chunks := make([]string, 0, utf8.RuneCountInString(text)/limit+1)
	chunkStart := 0
	prefix := ""
	used := 0
	openStack := make([]htmlOpenTag, 0, 4)
	lastNewlineIdx := -1
	var lastNewlineStack []htmlOpenTag
	lastSpaceIdx := -1
	var lastSpaceStack []htmlOpenTag

	i := 0
	for i < len(tokens) {
		t := tokens[i]
		tokenLen := utf8.RuneCountInString(t.text)
		newStack := applyHTMLToken(openStack, t)
		suffixLen := utf8.RuneCountInString(closingHTMLTags(newStack))

		if used+tokenLen+suffixLen > limit && i > chunkStart {
			splitIdx := i
			splitStack := append([]htmlOpenTag(nil), openStack...)
			if lastNewlineIdx > chunkStart {
				splitIdx = lastNewlineIdx
				splitStack = append([]htmlOpenTag(nil), lastNewlineStack...)
			} else if lastSpaceIdx > chunkStart {
				splitIdx = lastSpaceIdx
				splitStack = append([]htmlOpenTag(nil), lastSpaceStack...)
			}

			var sb strings.Builder
			sb.WriteString(prefix)
			for k := chunkStart; k < splitIdx; k++ {
				sb.WriteString(tokens[k].text)
			}
			sb.WriteString(closingHTMLTags(splitStack))
			chunks = append(chunks, sb.String())

			chunkStart = splitIdx
			prefix = openingHTMLTags(splitStack)
			used = utf8.RuneCountInString(prefix)
			openStack = splitStack
			lastNewlineIdx = -1
			lastNewlineStack = nil
			lastSpaceIdx = -1
			lastSpaceStack = nil
			i = chunkStart
			continue
		}

		openStack = newStack
		used += tokenLen
		if t.kind == htmlTokenText && t.text == "\n" {
			lastNewlineIdx = i + 1
			lastNewlineStack = append([]htmlOpenTag(nil), openStack...)
		} else if t.kind == htmlTokenText && (t.text == " " || t.text == "\t") {
			lastSpaceIdx = i + 1
			lastSpaceStack = append([]htmlOpenTag(nil), openStack...)
		}
		i++
	}

	if chunkStart < len(tokens) || len(chunks) == 0 {
		var sb strings.Builder
		sb.WriteString(prefix)
		for k := chunkStart; k < len(tokens); k++ {
			sb.WriteString(tokens[k].text)
		}
		sb.WriteString(closingHTMLTags(openStack))
		chunks = append(chunks, sb.String())
	}
	return chunks
}
