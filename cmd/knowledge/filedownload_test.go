package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MinimalFuture/linkai-cli/internal/api"
	"github.com/MinimalFuture/linkai-cli/internal/cmdutil"
)

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"报价单.pdf":           "报价单.pdf",
		"../../etc/passwd":  "_.._etc_passwd",
		`a\b:c*?.docx`:      "a_b_c__.docx",
		"  ..  ":            "f1",
		"con.txt":           "_con.txt",
		"line\nbreak\t.txt": "linebreak.txt",
	}
	for in, want := range cases {
		if got := sanitizeFileName(in, "f1"); got != want {
			t.Errorf("sanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sanitizeFileName("", "../x"); got != "file" {
		t.Errorf("unsafe fallback = %q, want file", got)
	}
}

func TestUniquePath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.pdf")
	os.WriteFile(p, []byte("x"), 0o644)
	got, err := uniquePath(p)
	if err != nil || got != filepath.Join(dir, "a (1).pdf") {
		t.Fatalf("uniquePath = %q, %v", got, err)
	}
}

type fakeKB struct {
	storage *httptest.Server
	api     *httptest.Server
	auth    []string // Authorization headers seen by storage
}

func newFakeKB(t *testing.T) *fakeKB {
	fk := &fakeKB{}
	fk.storage = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fk.auth = append(fk.auth, r.Header.Get("Authorization"))
		if r.URL.Path == "/broken" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte("content of " + r.URL.Path))
	}))
	files := []KnowledgeFile{
		{FileID: "1", FileName: "报告.pdf", Downloadable: true},
		{FileID: "2", FileName: "报告.pdf", Downloadable: true},
		{FileID: "3", FileName: "https://example.com", Downloadable: false},
		{FileID: "4", FileName: "gone.docx", Downloadable: true},
	}
	fk.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/cli/knowledge/files":
			data, _ := json.Marshal(KnowledgeFileListResult{Total: len(files), PageNum: 1, PageSize: 100, List: files})
			w.Write([]byte(`{"code":200,"message":"ok","data":` + string(data) + `}`))
		case fileDownloadPath:
			id := r.URL.Query().Get("file_id")
			target := fk.storage.URL + "/docs/" + id + ".pdf"
			if id == "4" {
				target = fk.storage.URL + "/broken"
			}
			for _, f := range files {
				if f.FileID == id {
					w.Header().Set("X-File-Name", url.PathEscape(f.FileName))
				}
			}
			http.Redirect(w, r, target, http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() { fk.api.Close(); fk.storage.Close() })
	return fk
}

func testFactory(apiURL string) (*cmdutil.Factory, *bytes.Buffer) {
	out := &bytes.Buffer{}
	client := api.New(apiURL, &http.Client{}, "secret-token")
	return &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{In: strings.NewReader(""), Out: out, ErrOut: &bytes.Buffer{}},
		APIClient: func() (*api.Client, error) { return client, nil },
	}, out
}

func TestDownloadAll(t *testing.T) {
	fk := newFakeKB(t)
	f, out := testFactory(fk.api.URL)
	dir := filepath.Join(t.TempDir(), "kb")

	err := fileDownloadRun(&FileDownloadOptions{Factory: f, Ctx: context.Background(), JSON: true, Code: "kb1", All: true, Out: dir})
	if err == nil || !strings.Contains(err.Error(), "1 file(s) failed") {
		t.Fatalf("err = %v, want one failure", err)
	}

	var summary DownloadSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatalf("summary json: %v\n%s", err, out.String())
	}
	if len(summary.Downloaded) != 2 || len(summary.Skipped) != 1 || len(summary.Failed) != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Failed[0].FileID != "4" || summary.Skipped[0].FileID != "3" {
		t.Errorf("wrong failed/skipped: %+v", summary)
	}

	first, _ := os.ReadFile(filepath.Join(dir, "报告.pdf"))
	second, _ := os.ReadFile(filepath.Join(dir, "报告 (1).pdf"))
	if string(first) != "content of /docs/1.pdf" || string(second) != "content of /docs/2.pdf" {
		t.Errorf("files = %q, %q", first, second)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(matches) != 0 {
		t.Errorf("leftover part files: %v", matches)
	}
	for _, a := range fk.auth {
		if a != "" {
			t.Errorf("storage received Authorization %q", a)
		}
	}
}

func TestDownloadOneToExplicitPath(t *testing.T) {
	fk := newFakeKB(t)
	f, out := testFactory(fk.api.URL)
	target := filepath.Join(t.TempDir(), "sub", "x.pdf")

	err := fileDownloadRun(&FileDownloadOptions{Factory: f, Ctx: context.Background(), Code: "kb1", FileID: "1", Out: target})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "content of /docs/1.pdf" {
		t.Errorf("content = %q", got)
	}
	if !strings.Contains(out.String(), "Saved "+target) {
		t.Errorf("output = %q", out.String())
	}
}

func TestDownloadFlagsValidation(t *testing.T) {
	f, _ := testFactory("http://unused")
	for _, args := range [][]string{{"kb1"}, {"kb1", "--all", "--file-id", "1"}} {
		cmd := NewCmdKnowledgeFileDownload(f, func(*FileDownloadOptions) error { return nil })
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil {
			t.Errorf("args %v: want validation error", args)
		}
	}
}
