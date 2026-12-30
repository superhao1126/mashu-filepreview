package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"file-preview/backend/internal/preview"

	"github.com/xuri/excelize/v2"
)

func TestXLSXPreviewsVisibleWorkbookContent(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	if _, err := book.NewSheet("隐藏"); err != nil {
		t.Fatal(err)
	}
	sheetIndex, err := book.NewSheet("数据")
	if err != nil {
		t.Fatal(err)
	}
	book.SetActiveSheet(sheetIndex)
	for _, err := range []error{
		book.SetSheetVisible("隐藏", false),
		book.SetCellValue("隐藏", "A1", "hidden-sheet-value"),
		book.SetCellValue("Sheet1", "A1", "第一张"),
		book.SetCellValue("数据", "C4", "<b>单元格</b>"),
		book.SetCellValue("数据", "A2", "hidden-column-value"),
		book.SetCellValue("数据", "C3", "hidden-row-value"),
		book.SetColVisible("数据", "A", false),
		book.SetRowVisible("数据", 3, false),
		book.SetColWidth("数据", "C", "C", 35),
		book.SetCellValue("数据", "B1", "合并标题"),
		book.MergeCell("数据", "B1", "C1"),
		book.SetPanes("数据", &excelize.Panes{Freeze: true, Split: false, XSplit: 1, YSplit: 1, TopLeftCell: "B2", ActivePane: "bottomRight"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	file, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}

	handler := testService(t, nil)
	job := responseView(t, uploadFile(handler, scopeA, "sample.xlsx", file.Bytes()), http.StatusAccepted)
	result := waitStatus(t, handler, job, scopeA, preview.Ready)
	if result.Kind != "spreadsheet" || result.Format != "xlsx" {
		t.Fatalf("unexpected XLSX preview: %+v", result)
	}
	artifact := call(handler, http.MethodGet, result.ArtifactURL, scopeA, nil)
	if artifact.Code != http.StatusOK || !strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("unexpected artifact: HTTP %d, %v", artifact.Code, artifact.Header())
	}
	if strings.Contains(artifact.Body.String(), "hidden-") {
		t.Fatal("artifact contains hidden workbook data")
	}
	var view struct {
		Active int
		Sheets []struct {
			Name       string
			Widths     []int
			Rows       map[int][]string
			Heights    map[int]int
			Merges     []struct {
				R1 int `json:"r1"`
				C1 int `json:"c1"`
				R2 int `json:"r2"`
				C2 int `json:"c2"`
			}
			FreezeRows int
			FreezeCols int
		}
	}
	if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Active != 1 || len(view.Sheets) != 2 || view.Sheets[1].Name != "数据" {
		t.Fatalf("unexpected sheet order or selection: %+v", view)
	}
	sheet := view.Sheets[1]
	if len(sheet.Widths) != 3 || sheet.Widths[0] != 0 || sheet.Widths[2] <= 200 {
		t.Fatalf("unexpected column layout: %v", sheet.Widths)
	}
	if height, ok := sheet.Heights[3]; !ok || height != 0 || len(sheet.Rows[4]) != 3 || sheet.Rows[4][2] != "<b>单元格</b>" {
		t.Fatalf("unexpected visible cells or row layout: %+v", sheet)
	}
	if len(sheet.Merges) != 1 || sheet.Merges[0].R1 != 1 || sheet.Merges[0].C1 != 1 || sheet.Merges[0].R2 != 1 || sheet.Merges[0].C2 != 2 {
		t.Fatalf("unexpected merged cells: %+v", sheet.Merges)
	}
	if sheet.FreezeRows != 1 || sheet.FreezeCols != 1 {
		t.Fatalf("unexpected freeze panes: rows=%d cols=%d", sheet.FreezeRows, sheet.FreezeCols)
	}
	if cached := responseView(t, uploadFile(handler, scopeA, "renamed.xlsx", file.Bytes()), http.StatusOK); cached.ID != job.ID {
		t.Fatalf("XLSX grid artifact was not reused: %+v", cached)
	}
}
