package postprocess

import (
	"regexp"
	"strings"
)

// 本文件移植自 app/core/vendor/document.py：整页输出的统一后处理。

var otslTagRe = regexp.MustCompile(`<(?:fcel|ecel|nl|lcel|ucel|xcel)>`)

var (
	reDollarDisplay = regexp.MustCompile(`(?s)\$\$?\s*\\\[\s*(.*?)\s*\\\]\s*\$\$?`)
	reDollarInline  = regexp.MustCompile(`(?s)\$\s*\\\(\s*(.*?)\s*\\\)\s*\$`)
	reBracketDisp   = regexp.MustCompile(`(?s)\\\[\s*(.*?)\s*\\\]`)
	reParenInline   = regexp.MustCompile(`(?s)\\\(\s*(.*?)\s*\\\)`)
	reBlockSplit    = regexp.MustCompile(`(\n\s*\n)`)
)

// postprocessMathDelimiters 把 LaTeX 定界符统一成 Markdown 数学定界符。
func postprocessMathDelimiters(markdown string) string {
	if markdown == "" {
		return markdown
	}
	markdown = strings.ReplaceAll(markdown, `\[\[`, `\[`)
	markdown = strings.ReplaceAll(markdown, `\]\]`, `\]`)
	markdown = reDollarDisplay.ReplaceAllString(markdown, ` $$ ${1} $$ `)
	markdown = reDollarInline.ReplaceAllString(markdown, ` $ ${1} $`)
	markdown = reBracketDisp.ReplaceAllString(markdown, ` $$ ${1} $$ `)
	markdown = reParenInline.ReplaceAllString(markdown, ` $ ${1} $`)
	return markdown
}

// postprocessOTSLTables 会把疑似 OTSL 的块转成 HTML 表格；转换失败保留原文。
func postprocessOTSLTables(markdown string) string {
	if markdown == "" || !otslTagRe.MatchString(markdown) {
		return markdown
	}
	// Python re.split 带捕获组：parts 交替为 [正文, 分隔符, 正文, 分隔符…]，
	// Go regexp.Split 对捕获子式行为一致。
	parts := reBlockSplit.Split(markdown, -1)
	inFence := false
	var out strings.Builder
	for i := 0; i < len(parts); i += 2 {
		text := parts[i]
		sep := ""
		if i+1 < len(parts) {
			sep = parts[i+1]
		}
		stripped := strings.TrimSpace(text)
		shouldSkip := inFence
		if strings.Count(stripped, "```")%2 == 1 {
			inFence = !inFence
			shouldSkip = true
		}
		if !shouldSkip && otslTagRe.MatchString(stripped) {
			if html := ConvertOTSLToHTML(stripped); html != "" {
				text = html
			}
		}
		out.WriteString(text)
		out.WriteString(sep)
	}
	return out.String()
}

func postprocessE2EMarkdown(result string, convertOTSL bool) string {
	result = postprocessMathDelimiters(result)
	if convertOTSL {
		result = postprocessOTSLTables(result)
	}
	return result
}

// cleanTruncatedRepeats 截断尾部周期性重复：保留一个周期 + 余数部分。
// 只对 ≥8000 个字符的长输出生效（与 Python 一致按 Unicode 码点计数）。
func cleanTruncatedRepeats(text string) string {
	const (
		minTextLen     = 8000
		maxPeriod      = 200
		minPeriod      = 1
		minRepeatChars = 100
		minRepeatTimes = 5
	)
	runes := []rune(text)
	n := len(runes)
	if n < minTextLen {
		return text
	}
	upper := maxPeriod
	if n-1 < upper {
		upper = n - 1
	}
	for unitLen := minPeriod; unitLen <= upper; unitLen++ {
		if runes[n-1] != runes[n-1-unitLen] {
			continue
		}
		matchLen := 1
		idx := n - 2
		for idx >= unitLen && runes[idx] == runes[idx-unitLen] {
			matchLen++
			idx--
		}
		totalLen := matchLen + unitLen
		repeatTimes := totalLen / unitLen
		tailLen := totalLen % unitLen
		if repeatTimes >= minRepeatTimes && totalLen >= minRepeatChars {
			head := runes[:n-totalLen+unitLen]
			tail := runes[n-tailLen:]
			return string(head) + string(tail)
		}
	}
	return text
}

// FinalizeDocument 是整页识别输出的最终定稿：去重复 → 数学定界符 → OTSL 表格。
func FinalizeDocument(text string) string {
	return postprocessE2EMarkdown(cleanTruncatedRepeats(text), true)
}
