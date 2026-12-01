package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Ordered 是保持键插入顺序的 JSON 对象：
// Python 版 json.loads 生成 dict（保持解析顺序），Go 原生 map 不保证，
// KIE 结果的展示顺序跟随模型输出，这里做等价实现。
type Ordered struct {
	keys []string
	vals map[string]any
}

func NewOrdered() *Ordered {
	return &Ordered{vals: map[string]any{}}
}

func (o *Ordered) Set(key string, v any) {
	if _, exists := o.vals[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

func (o *Ordered) Get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

// MarshalJSON 输出保持键序的紧凑 JSON。
func (o *Ordered) MarshalJSON() ([]byte, error) {
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		sb.Write(kb)
		sb.WriteByte(':')
		vb, err := json.Marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		sb.Write(vb)
	}
	sb.WriteByte('}')
	return []byte(sb.String()), nil
}

// MarshalIndentOrdered 以给定缩进美化输出（对齐 Python json.dumps(indent=2)；
// 非 ASCII 与 HTML 字符均不转义，见 MarshalNoEscape）。
func MarshalIndentOrdered(v any, prefix, indent string) ([]byte, error) {
	compact, err := MarshalNoEscape(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, compact, prefix, indent); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseOrderedJSON 解析 JSON 文本，对象保持键序；嵌套结构同样有序。
func ParseOrderedJSON(text string) (*Ordered, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("不是 JSON 对象")
	}
	return decodeObject(dec)
}

func decodeObject(dec *json.Decoder) (*Ordered, error) {
	obj := NewOrdered()
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("非法对象键")
		}
		v, err := decodeValue(dec)
		if err != nil {
			return nil, err
		}
		obj.Set(key, v)
	}
	if _, err := dec.Token(); err != nil { // 吃掉 '}'
		return nil, err
	}
	return obj, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); ok {
		switch d {
		case '{':
			return decodeObject(dec)
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
	}
	if n, ok := tok.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i, nil
		}
		if f, err := n.Float64(); err == nil {
			return f, nil
		}
		return n.String(), nil
	}
	return tok, nil
}

// orderedSchema 拼 KIE 提示词里的 schema JSON（键序=用户输入序，缩进 4）。
func orderedSchema(fields []string) string {
	obj := NewOrdered()
	for _, f := range fields {
		obj.Set(f, "")
	}
	// 字符串键 + 空串值不可能序列化失败，err 分支实际不可达。
	data, _ := MarshalIndentOrdered(obj, "", "    ")
	return string(data)
}
