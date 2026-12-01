// Package postprocess 移植自 Python 版 app/core/vendor/{otsl,document}.py，
// 行为逐函数对齐：OTSL 表格标记 → HTML <table>，整页 Markdown 定稿。
package postprocess

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	rowBreak = "<nl>"
	cellTag  = "<fcel>"
	emptyTag = "<ecel>"
	leftTag  = "<lcel>"
	upTag    = "<ucel>"
	bothTag  = "<xcel>"
)

var allTags = []string{cellTag, emptyTag, leftTag, upTag, bothTag, rowBreak}

var tagRe = func() *regexp.Regexp {
	quoted := make([]string, len(allTags))
	for i, t := range allTags {
		quoted[i] = regexp.QuoteMeta(t)
	}
	return regexp.MustCompile("(" + strings.Join(quoted, "|") + ")")
}()

var (
	setOrigin = map[string]bool{cellTag: true, emptyTag: true}
	setRight  = map[string]bool{leftTag: true, bothTag: true}
	setDown   = map[string]bool{upTag: true, bothTag: true}
)

// otslCell 是落到矩形网格上的已解析单元格。
type otslCell struct {
	text             string
	row, column      int
	rowspan, colspan int
}

func tagOf(chunk string) string {
	for _, t := range allTags {
		if strings.HasPrefix(chunk, t) {
			return t
		}
	}
	return ""
}

// splitChunks 把一行拆成“一个标签 + 其后的文本”若干块。
func splitChunks(line string) []string {
	idx := tagRe.FindAllStringIndex(line, -1)
	chunks := make([]string, 0, len(idx))
	for i, m := range idx {
		end := len(line)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		chunks = append(chunks, line[m[0]:end])
	}
	return chunks
}

// requiredWidth 为保留行内最后一段内容必须保住的前置单元格数。
func requiredWidth(chunks []string) int {
	width := 0
	for position, chunk := range chunks {
		if tagOf(chunk) == cellTag {
			width = position + 1
		}
	}
	return width
}

// targetWidth 选出所有行补齐/截断到的统一列数：在“每行最少保留列数”与
// “最长行”之间取总代价（截断+补齐总量）最小的宽度。
func targetWidth(rows [][]string) int {
	lower, upper := 0, 0
	for _, row := range rows {
		if w := requiredWidth(row); w > lower {
			lower = w
		}
		if len(row) > upper {
			upper = len(row)
		}
	}
	bestWidth, bestCost := upper, -1
	for width := lower; width <= upper; width++ {
		cost := 0
		for _, row := range rows {
			d := len(row) - width
			if d < 0 {
				d = -d
			}
			cost += d
		}
		if bestCost < 0 || cost < bestCost {
			bestWidth, bestCost = width, cost
		}
	}
	return bestWidth
}

// padRows 把每行补齐到同一单元格数，便于按网格索引。
func padRows(otsl string) string {
	text := strings.TrimSpace(otsl)
	if !strings.Contains(text, rowBreak) {
		return text + rowBreak
	}
	var rows [][]string
	for _, line := range strings.Split(text, rowBreak) {
		if chunks := splitChunks(line); len(chunks) > 0 {
			rows = append(rows, chunks)
		}
	}
	if len(rows) == 0 {
		return rowBreak
	}
	width := targetWidth(rows)
	padded := make([]string, 0, len(rows))
	for _, chunks := range rows {
		fixed := chunks
		if len(fixed) > width {
			fixed = fixed[:width]
		}
		for len(fixed) < width {
			fixed = append(fixed, emptyTag)
		}
		padded = append(padded, strings.Join(fixed, ""))
	}
	return strings.Join(padded, rowBreak) + rowBreak
}

// parseGrid 返回补齐后的平行标签网格与文本网格。
func parseGrid(otsl string) ([][]string, [][]string) {
	var tagRows, textRows [][]string
	for _, line := range strings.Split(otsl, rowBreak) {
		chunks := splitChunks(line)
		if len(chunks) == 0 {
			continue
		}
		var tags, texts []string
		for _, chunk := range chunks {
			tag := tagOf(chunk)
			tags = append(tags, tag)
			if tag == cellTag {
				texts = append(texts, chunk[len(tag):])
			} else {
				texts = append(texts, "")
			}
		}
		tagRows = append(tagRows, tags)
		textRows = append(textRows, texts)
	}
	width := 0
	for _, row := range tagRows {
		if len(row) > width {
			width = len(row)
		}
	}
	for i := range tagRows {
		for len(tagRows[i]) < width {
			tagRows[i] = append(tagRows[i], emptyTag)
		}
	}
	for i := range textRows {
		for len(textRows[i]) < width {
			textRows[i] = append(textRows[i], "")
		}
	}
	return tagRows, textRows
}

// resolveCells 把“起点标签”变成单元格，并按延续标签量出跨行/跨列。
func resolveCells(tagRows, textRows [][]string) []*otslCell {
	height := len(tagRows)
	var cells []*otslCell
	for rowIndex, tags := range tagRows {
		for column, tag := range tags {
			if !setOrigin[tag] {
				continue
			}
			colspan := 1
			for column+colspan < len(tags) && setRight[tags[column+colspan]] {
				colspan++
			}
			rowspan := 1
			for rowIndex+rowspan < height && column < len(tagRows[rowIndex+rowspan]) &&
				setDown[tagRows[rowIndex+rowspan][column]] {
				rowspan++
			}
			text := ""
			if tag == cellTag {
				text = textRows[rowIndex][column]
			}
			cells = append(cells, &otslCell{
				text: strings.TrimSpace(text), row: rowIndex, column: column,
				rowspan: rowspan, colspan: colspan,
			})
		}
	}
	return cells
}

// renderHTML 按“逐列走格”的方式渲染，输入自相矛盾时也输出结构完好的表格。
func renderHTML(cells []*otslCell, numRows, numCols int) string {
	if len(cells) == 0 {
		return ""
	}
	grid := make([][]*otslCell, numRows)
	for i := range grid {
		grid[i] = make([]*otslCell, numCols)
	}
	for _, cell := range cells {
		for row := cell.row; row < cell.row+cell.rowspan && row < numRows; row++ {
			for column := cell.column; column < cell.column+cell.colspan && column < numCols; column++ {
				if row >= 0 && column >= 0 {
					grid[row][column] = cell
				}
			}
		}
	}

	coveredUntil := map[int]int{}
	var parts strings.Builder
	for row := 0; row < numRows; row++ {
		parts.WriteString("<tr>")
		column := 0
		for column < numCols {
			if coveredUntil[column] > row {
				column++
				continue
			}
			cell := grid[row][column]
			if cell == nil || cell.row != row || cell.column != column {
				// 没有起点的延续标记：占住该列，保证行宽与网格一致。
				parts.WriteString("<td></td>")
				column++
				continue
			}
			colspan := 1
			for column+colspan < numCols && grid[row][column+colspan] == cell {
				colspan++
			}
			rowspan := 1
			for row+rowspan < numRows {
				full := true
				for offset := column; offset < column+colspan; offset++ {
					if grid[row+rowspan][offset] != cell {
						full = false
						break
					}
				}
				if !full {
					break
				}
				rowspan++
			}
			attrs := ""
			if rowspan > 1 {
				attrs += ` rowspan="` + strconv.Itoa(rowspan) + `"`
			}
			if colspan > 1 {
				attrs += ` colspan="` + strconv.Itoa(colspan) + `"`
			}
			parts.WriteString("<td" + attrs + ">" + cell.text + "</td>")
			for offset := column; offset < column+colspan; offset++ {
				if coveredUntil[offset] < row+rowspan {
					coveredUntil[offset] = row + rowspan
				}
			}
			column += colspan
		}
		parts.WriteString("</tr>")
	}
	return "<table>" + parts.String() + "</table>"
}

// ConvertOTSLToHTML 把一个 OTSL 表格转成 HTML <table>；无内容时返回空串。
func ConvertOTSLToHTML(otsl string) string {
	tagRows, textRows := parseGrid(padRows(otsl))
	cells := resolveCells(tagRows, textRows)
	numRows := len(tagRows)
	numCols := 0
	for _, row := range tagRows {
		if len(row) > numCols {
			numCols = len(row)
		}
	}
	return renderHTML(cells, numRows, numCols)
}
