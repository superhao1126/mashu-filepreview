package office

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/text"
)

func RenderDelimitedWorkbook(ctx context.Context, input *os.File, format string, output io.Writer, artifactLimit int64) (size int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	decoded, err := text.OpenDecoded(ctx, input)
	if err != nil {
		return 0, err
	}
	reader := csv.NewReader(&crNormalizingReader{src: bufio.NewReader(decoded)})
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	if format == "tsv" {
		reader.Comma = '\t'
	}

	limit := min(artifactLimit, maxWorkbookBytes)
	budget := workbookBudget{bytes: limit, cells: maxWorkbookCells}
	sheet := workbookSheet{
		Name:      strings.ToUpper(format),
		Rows:      map[int][]string{},
		Heights:   map[int]int{},
		RowHeight: 24,
	}
	var colUnits []int
	for row := 1; ; row++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		if row > maxWorkbookRows {
			return 0, ErrWorkbookTooLarge
		}
		budget.cells -= int64(len(record))
		maxLines := 1
		if len(record) > len(colUnits) {
			grown := make([]int, len(record))
			copy(grown, colUnits)
			colUnits = grown
		}
		for col, value := range record {
			budget.bytes -= int64(len(value))
			units, lines := cellDisplayMetrics(value)
			if units > colUnits[col] {
				colUnits[col] = units
			}
			if lines > maxLines {
				maxLines = lines
			}
		}
		if budget.cells < 0 || budget.bytes < 0 {
			return 0, ErrWorkbookTooLarge
		}
		sheet.Rows[row] = record
		sheet.RowCount = row
		if maxLines > 1 {
			sheet.Heights[row] = min(96, maxLines*20+4)
		}
	}
	if sheet.RowCount == 0 {
		return 0, errors.New("empty delimited table")
	}
	sheet.Widths = make([]int, len(colUnits))
	for i, units := range colUnits {
		sheet.Widths[i] = max(72, min(360, units*8+24))
	}
	view := workbookView{Sheets: []workbookSheet{sheet}, Active: 0}
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(view); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return 0, ErrWorkbookTooLarge
		}
		return 0, err
	}
	return limit - writer.Remaining, nil
}

// cellDisplayMetrics estimates the widest line (in narrow character units) and line count.
func cellDisplayMetrics(value string) (maxUnits int, lines int) {
	lines = 1
	units := 0
	for _, r := range value {
		if r == '\n' {
			if units > maxUnits {
				maxUnits = units
			}
			units = 0
			lines++
			continue
		}
		if r >= 0x1100 {
			units += 2
		} else {
			units++
		}
	}
	if units > maxUnits {
		maxUnits = units
	}
	return maxUnits, lines
}

// crNormalizingReader turns CRLF and lone CR into LF so legacy Mac/Excel CSV files parse cleanly.
type crNormalizingReader struct {
	src *bufio.Reader
}

func (r *crNormalizingReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	for n < len(p) {
		b, err := r.src.ReadByte()
		if err != nil {
			if n > 0 && errors.Is(err, io.EOF) {
				return n, nil
			}
			return n, err
		}
		if b == '\r' {
			if next, peekErr := r.src.Peek(1); peekErr == nil && next[0] == '\n' {
				_, _ = r.src.ReadByte()
			}
			b = '\n'
		}
		p[n] = b
		n++
	}
	return n, nil
}
