package office

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/xuri/excelize/v2"

	"file-preview/backend/internal/preview/common"
)

const (
	WorkbookProfile       = "workbook-grid-v2"
	legacyWorkbookProfile = "workbook-grid-v1"
	// Bound the amount of data decoded by a single preview tab independently of the ZIP size.
	maxWorkbookBytes  = 16 << 20
	maxWorkbookCells  = 500_000
	maxWorkbookRows   = 200_000
	maxWorkbookMerges = 10_000
	maxFreezeRows     = 20
	maxFreezeCols     = 10
)

var ErrWorkbookTooLarge = errors.New("workbook exceeds preview limits")

func IsWorkbookProfile(profile string) bool {
	return profile == WorkbookProfile || strings.HasPrefix(profile, WorkbookProfile+":") ||
		profile == legacyWorkbookProfile || strings.HasPrefix(profile, legacyWorkbookProfile+":")
}

func IsSpreadsheetFormat(format string) bool {
	switch format {
	case "xlsx", "xlsm", "xltx", "xls", "xlt", "et", "ett", "ods", "ots", "fods", "csv", "tsv":
		return true
	default:
		return false
	}
}

// IsOfficeSpreadsheetFormat reports whether format is an Office/ODF spreadsheet
// that supports both workbook grid rendering and native LibreOffice PDF rendering.
func IsOfficeSpreadsheetFormat(format string) bool {
	switch format {
	case "xlsx", "xlsm", "xltx", "xls", "xlt", "et", "ett", "ods", "ots", "fods":
		return true
	default:
		return false
	}
}

type workbookView struct {
	Sheets []workbookSheet `json:"sheets"`
	Active int             `json:"active"`
}

type workbookMerge struct {
	StartRow int `json:"r1"` // 1-based
	StartCol int `json:"c1"` // 0-based
	EndRow   int `json:"r2"` // 1-based inclusive
	EndCol   int `json:"c2"` // 0-based inclusive
}

type workbookSheet struct {
	Name       string           `json:"name"`
	Widths     []int            `json:"widths"` // Zero means hidden.
	Rows       map[int][]string `json:"rows"`
	RowCount   int              `json:"rowCount"`
	RowHeight  int              `json:"rowHeight"`
	Heights    map[int]int      `json:"heights,omitempty"` // Zero means hidden.
	Merges     []workbookMerge  `json:"merges,omitempty"`
	FreezeRows int              `json:"freezeRows,omitempty"`
	FreezeCols int              `json:"freezeCols,omitempty"`
}

type workbookBudget struct {
	bytes, cells int64
}

func RenderWorkbook(ctx context.Context, input io.Reader, output io.Writer, artifactLimit int64) (size int64, err error) {
	defer func() {
		if recover() != nil {
			size, err = 0, errors.New("spreadsheet parser failed")
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	file, err := excelize.OpenReader(input, excelize.Options{
		UnzipSizeLimit: 256 << 20, UnzipXMLSizeLimit: 8 << 20,
	})
	if err != nil {
		return 0, err
	}
	defer file.Close()

	limit := min(artifactLimit, maxWorkbookBytes)
	budget := workbookBudget{bytes: limit, cells: maxWorkbookCells}
	view := workbookView{}
	for index, name := range file.GetSheetList() {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		visible, err := file.GetSheetVisible(name)
		if err != nil {
			return 0, err
		}
		if !visible {
			continue
		}
		sheet, err := readWorkbookSheet(ctx, file, name, &budget)
		if err != nil {
			return 0, fmt.Errorf("worksheet %d: %w", index+1, err)
		}
		if index == file.GetActiveSheetIndex() {
			view.Active = len(view.Sheets)
		}
		view.Sheets = append(view.Sheets, sheet)
	}
	if len(view.Sheets) == 0 {
		return 0, errors.New("no visible worksheets")
	}
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	encoder := json.NewEncoder(writer)
	if err := encoder.Encode(view); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return 0, ErrWorkbookTooLarge
		}
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func readWorkbookSheet(ctx context.Context, file *excelize.File, name string, budget *workbookBudget) (workbookSheet, error) {
	sheet := workbookSheet{Name: name, Rows: map[int][]string{}, Heights: map[int]int{}, RowHeight: 24}
	rows, err := file.Rows(name)
	if err != nil {
		return sheet, err
	}
	defer rows.Close()
	columns := 0
	for row := 1; rows.Next(); row++ {
		if err := ctx.Err(); err != nil {
			return sheet, err
		}
		values, err := rows.Columns()
		if err != nil {
			return sheet, err
		}
		if len(values) == 0 {
			continue
		}
		if row > maxWorkbookRows {
			return sheet, ErrWorkbookTooLarge
		}
		opts := rows.GetRowOpts()
		if opts.Hidden {
			sheet.Heights[row] = 0
			continue
		}
		budget.cells -= int64(len(values))
		for _, value := range values {
			budget.bytes -= int64(len(value))
		}
		if budget.cells < 0 || budget.bytes < 0 {
			return sheet, ErrWorkbookTooLarge
		}
		sheet.Rows[row] = values
		sheet.RowCount = row
		columns = max(columns, len(values))
		height := int(math.Round(opts.Height * 4 / 3))
		if height > sheet.RowHeight {
			sheet.Heights[row] = min(height, 96)
		}
	}
	if err := rows.Error(); err != nil {
		return sheet, err
	}
	sheet.Widths = make([]int, columns)
	for column := range columns {
		if err := ctx.Err(); err != nil {
			return sheet, err
		}
		letter, err := excelize.ColumnNumberToName(column + 1)
		if err != nil {
			return sheet, err
		}
		visible, err := file.GetColVisible(name, letter)
		if err != nil {
			return sheet, err
		}
		if !visible {
			continue
		}
		width, err := file.GetColWidth(name, letter)
		if err != nil {
			return sheet, err
		}
		sheet.Widths[column] = max(48, min(1790, int(math.Round(width*7+5))))
	}
	for _, values := range sheet.Rows {
		for column := range values {
			if sheet.Widths[column] == 0 {
				values[column] = ""
			}
		}
	}
	if merges, err := file.GetMergeCells(name); err == nil && len(merges) > 0 {
		out := make([]workbookMerge, 0, min(len(merges), maxWorkbookMerges))
		for _, m := range merges {
			if len(out) >= maxWorkbookMerges {
				break
			}
			c1, r1, err1 := excelize.CellNameToCoordinates(m.GetStartAxis())
			c2, r2, err2 := excelize.CellNameToCoordinates(m.GetEndAxis())
			if err1 != nil || err2 != nil || r1 < 1 || c1 < 1 || r2 < r1 || c2 < c1 {
				continue
			}
			if r1 > maxWorkbookRows || r2 > maxWorkbookRows {
				continue
			}
			// Keep only merges that overlap the populated area or small header spans.
			if r1 > sheet.RowCount && r2 > max(sheet.RowCount, 100) {
				continue
			}
			if c2 > len(sheet.Widths) && c2 <= 512 {
				for len(sheet.Widths) < c2 {
					colIdx := len(sheet.Widths)
					letter, err := excelize.ColumnNumberToName(colIdx + 1)
					if err != nil {
						sheet.Widths = append(sheet.Widths, 88)
						continue
					}
					if visible, err := file.GetColVisible(name, letter); err == nil && !visible {
						sheet.Widths = append(sheet.Widths, 0)
						continue
					}
					w := 88
					if width, err := file.GetColWidth(name, letter); err == nil {
						w = max(48, min(1790, int(math.Round(width*7+5))))
					}
					sheet.Widths = append(sheet.Widths, w)
				}
			}
			if c2 > len(sheet.Widths) {
				continue
			}
			if r2 > sheet.RowCount {
				sheet.RowCount = r2
			}
			out = append(out, workbookMerge{
				StartRow: r1,
				StartCol: c1 - 1,
				EndRow:   r2,
				EndCol:   c2 - 1,
			})
		}
		if len(out) > 0 {
			sheet.Merges = out
		}
	}
	if panes, err := file.GetPanes(name); err == nil && panes.Freeze {
		if panes.YSplit > 0 {
			sheet.FreezeRows = min(panes.YSplit, maxFreezeRows)
		}
		if panes.XSplit > 0 {
			sheet.FreezeCols = min(panes.XSplit, maxFreezeCols)
		}
	}
	return sheet, nil
}
