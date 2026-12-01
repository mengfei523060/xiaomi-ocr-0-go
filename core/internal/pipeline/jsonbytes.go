package pipeline

import (
	"bytes"
	"encoding/json"
	"unicode/utf16"
	"unicode/utf8"
)

// MarshalNoEscape 对齐 Python json.dumps(..., ensure_ascii=False)：
// 非 ASCII 原样输出 UTF-8，<>& 不做 HTML 转义。Go stdlib 只能关 HTML
// 转义，非 ASCII 的 \uXXXX 需再解一层——KIE 的中文 schema 进 prompt、
// content 字符串、响应字节三处都依赖这个等价性。
func MarshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return unescapeNonASCII(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// unescapeNonASCII 把 JSON 字符串里的 \uXXXX（码点 ≥0x80，含代理对）还原为 UTF-8。
// 控制字符等 ASCII 转义保持原样（Python ensure_ascii=False 同样保留它们）。
func unescapeNonASCII(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] != '\\' {
			out = append(out, b[i])
			i++
			continue
		}
		if i+1 >= len(b) {
			out = append(out, b[i])
			i++
			continue
		}
		if b[i+1] != 'u' || i+5 >= len(b) {
			out = append(out, b[i], b[i+1])
			i += 2
			continue
		}
		r1, ok1 := hex4(b[i+2 : i+6])
		if !ok1 || r1 < 0x80 {
			out = append(out, b[i], b[i+1])
			i += 2
			continue
		}
		consumed, r := 6, rune(r1)
		if utf16.IsSurrogate(rune(r1)) && i+11 < len(b) && b[i+6] == '\\' && b[i+7] == 'u' {
			if r2, ok2 := hex4(b[i+8 : i+12]); ok2 {
				if combined := utf16.DecodeRune(rune(r1), rune(r2)); combined != utf8.RuneError {
					consumed, r = 12, combined
				}
			}
		}
		out = utf8.AppendRune(out, r)
		i += 2 + consumed
	}
	return out
}

func hex4(b []byte) (uint16, bool) {
	var v uint16
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			v = v<<4 | uint16(c-'0')
		case c >= 'a' && c <= 'f':
			v = v<<4 | uint16(c-'a'+10)
		case c >= 'A' && c <= 'F':
			v = v<<4 | uint16(c-'A'+10)
		default:
			return 0, false
		}
	}
	return v, true
}
