package office

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "delimited-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func encodeGB18030(t *testing.T, s string) []byte {
	t.Helper()
	out, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func encodeUTF16(t *testing.T, s string, endian xunicode.Endianness) []byte {
	t.Helper()
	out, err := xunicode.UTF16(endian, xunicode.UseBOM).NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRenderDelimitedWorkbookCSVAndTSV(t *testing.T) {
	t.Run("csv-gbk-quoted-multiline", func(t *testing.T) {
		raw := "姓名,部门,备注\r\n张三,\"技术,研发\",\"第一行\n第二行\"\r\n李四,产品\r\n"
		var out bytes.Buffer
		n, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, encodeGB18030(t, raw)), "csv", &out, 1<<20)
		if err != nil {
			t.Fatalf("RenderDelimitedWorkbook csv failed: %v", err)
		}
		if int64(out.Len()) != n {
			t.Fatalf("size mismatch: got %d, buffer %d", n, out.Len())
		}
		var view workbookView
		if err := json.Unmarshal(out.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if len(view.Sheets) != 1 || view.Active != 0 || view.Sheets[0].Name != "CSV" {
			t.Fatalf("unexpected view: %+v", view)
		}
		sheet := view.Sheets[0]
		if sheet.RowCount != 3 || len(sheet.Widths) != 3 {
			t.Fatalf("unexpected dimensions: rows=%d widths=%v", sheet.RowCount, sheet.Widths)
		}
		if sheet.Rows[1][0] != "姓名" || sheet.Rows[2][1] != "技术,研发" || sheet.Rows[2][2] != "第一行\n第二行" {
			t.Fatalf("unexpected cells: %+v", sheet.Rows)
		}
		if sheet.Heights[2] <= sheet.RowHeight {
			t.Fatalf("expected increased height for multiline row, got %v", sheet.Heights)
		}
	})

	t.Run("csv-utf8-bom-and-legacy-cr", func(t *testing.T) {
		raw := append([]byte{0xef, 0xbb, 0xbf}, []byte("列A,列B\r值1,值2\r")...)
		var out bytes.Buffer
		if _, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, raw), "csv", &out, 1<<20); err != nil {
			t.Fatalf("BOM+CR csv failed: %v", err)
		}
		var view workbookView
		if err := json.Unmarshal(out.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Sheets[0].RowCount != 2 || view.Sheets[0].Rows[1][0] != "列A" {
			t.Fatalf("unexpected BOM+CR result: %+v", view.Sheets[0].Rows)
		}
	})

	t.Run("tsv-utf16le-bom", func(t *testing.T) {
		raw := "编号\t名称\t金额\n1001\t示例项目\t99.50\n"
		var out bytes.Buffer
		if _, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, encodeUTF16(t, raw, xunicode.LittleEndian)), "tsv", &out, 1<<20); err != nil {
			t.Fatalf("UTF-16LE tsv failed: %v", err)
		}
		var view workbookView
		if err := json.Unmarshal(out.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Sheets[0].Name != "TSV" || view.Sheets[0].Rows[2][1] != "示例项目" {
			t.Fatalf("unexpected TSV result: %+v", view.Sheets[0])
		}
	})

	t.Run("rejects-binary-and-empty-and-oversize", func(t *testing.T) {
		var out bytes.Buffer
		if _, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}), "csv", &out, 1<<20); err == nil {
			t.Fatal("binary file accepted as CSV")
		}
		if _, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, []byte{0xef, 0xbb, 0xbf}), "csv", &out, 1<<20); err == nil {
			t.Fatal("empty BOM-only CSV accepted")
		}
		huge := strings.Repeat("a,b,c,d\n", 100)
		if _, err := RenderDelimitedWorkbook(context.Background(), tempBytesFile(t, []byte(huge)), "csv", &out, 128); !errors.Is(err, ErrWorkbookTooLarge) {
			t.Fatalf("expected ErrWorkbookTooLarge, got %v", err)
		}
	})
}
