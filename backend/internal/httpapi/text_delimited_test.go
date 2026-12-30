package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"file-preview/backend/internal/preview"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestCSVAndTSVPreviewUploadsAndLinks(t *testing.T) {
	handler := sourceService(t, nil)

	csvGBK, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("姓名,城市,说明\r\n张三,上海,\"含逗号,字段\"\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	job := responseView(t, uploadFile(handler, scopeA, "清单.csv", csvGBK), http.StatusAccepted)
	ready := waitStatus(t, handler, job, scopeA, preview.Ready)
	if ready.Kind != "spreadsheet" || ready.Format != "csv" {
		t.Fatalf("unexpected CSV preview: %+v", ready)
	}
	artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
	if artifact.Code != http.StatusOK || !strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("unexpected CSV artifact: HTTP %d, %v", artifact.Code, artifact.Header())
	}
	var view struct {
		Active int
		Sheets []struct {
			Name     string
			RowCount int
			Widths   []int
			Rows     map[int][]string
		}
	}
	if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Sheets) != 1 || view.Sheets[0].Name != "CSV" || view.Sheets[0].RowCount != 2 || view.Sheets[0].Rows[2][2] != "含逗号,字段" {
		t.Fatalf("unexpected CSV grid: %+v", view)
	}

	// URL import reuses cached CSV artifact for identical bytes.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/list.csv":
			w.Write(csvGBK)
		case "/metrics.tsv":
			w.Write([]byte("指标\t数值\n延迟\t12ms\n"))
		}
	}))
	defer origin.Close()

	reused := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/list.csv"}), http.StatusOK)
	if reused.ID != job.ID {
		t.Fatalf("CSV URL import did not reuse cached upload: got %s want %s", reused.ID, job.ID)
	}

	tsvJob := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/metrics.tsv"}), http.StatusAccepted)
	tsvReady := waitStatus(t, handler, tsvJob, scopeA, preview.Ready)
	if tsvReady.Kind != "spreadsheet" || tsvReady.Format != "tsv" {
		t.Fatalf("unexpected TSV preview: %+v", tsvReady)
	}

	badCSV := responseView(t, uploadFile(handler, scopeA, "fake.csv", []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}), http.StatusAccepted)
	failed := waitStatus(t, handler, badCSV, scopeA, preview.Failed)
	if failed.ErrorCode != "invalid_input" {
		t.Fatalf("binary CSV got error_code=%q, want invalid_input", failed.ErrorCode)
	}
}

func TestExtendedTextFormatsAndGBKEncoding(t *testing.T) {
	handler := testService(t, nil)

	gbkText, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("中文日志：服务启动成功\n第二行\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
		want string
		ext  string
	}{
		{"gbk.txt", gbkText, "中文日志：服务启动成功\n第二行\n", "txt"},
		{"app.log", gbkText, "中文日志：服务启动成功\n第二行\n", "log"},
		{"config.json", []byte(`{"name":"麻薯","ok":true}`), `{"name":"麻薯","ok":true}`, "json"},
		{"pom.xml", []byte("<project><name>示例</name></project>"), "<project><name>示例</name></project>", "xml"},
		{"deploy.yaml", []byte("service: preview\nport: 7788\n"), "service: preview\nport: 7788\n", "yaml"},
		{"ci.yml", []byte("steps:\n  - test\n"), "steps:\n  - test\n", "yml"},
		{"readme.md", []byte("# 标题\n\n正文 **加粗**\n"), "# 标题\n\n正文 **加粗**\n", "md"},
		{"app.ini", []byte("[server]\nport=7788\n"), "[server]\nport=7788\n", "ini"},
		{"nginx.conf", []byte("worker_processes auto;\n"), "worker_processes auto;\n", "conf"},
		{"app.properties", []byte("app.name=file-preview\n"), "app.name=file-preview\n", "properties"},
		{"schema.sql", []byte("SELECT 1;\n"), "SELECT 1;\n", "sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := responseView(t, uploadFile(handler, scopeA, tc.name, tc.body), http.StatusAccepted)
			ready := waitStatus(t, handler, job, scopeA, preview.Ready)
			if ready.Kind != "text" || ready.Format != tc.ext {
				t.Fatalf("unexpected text preview: %+v", ready)
			}
			artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
			if artifact.Code != http.StatusOK || artifact.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
				artifact.Body.String() != tc.want {
				t.Fatalf("unexpected artifact for %s: HTTP %d ct=%q body=%q", tc.name, artifact.Code, artifact.Header().Get("Content-Type"), artifact.Body.String())
			}
		})
	}

	badJSON := responseView(t, uploadFile(handler, scopeA, "broken.json", []byte{0x00, 0x01, 0xff}), http.StatusAccepted)
	failed := waitStatus(t, handler, badJSON, scopeA, preview.Failed)
	if failed.ErrorCode != "invalid_input" {
		t.Fatalf("binary json got error_code=%q, want invalid_input", failed.ErrorCode)
	}
}
