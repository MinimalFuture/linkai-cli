package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDownload_FollowsRedirectWithoutToken(t *testing.T) {
	var storageAuth string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storageAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":500,"note":"a json file is still file content"}`))
	}))
	defer storage.Close()

	var apiAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiAuth = r.Header.Get("Authorization")
		if r.URL.Query().Get("file_id") != "f1" {
			t.Errorf("file_id = %q", r.URL.Query().Get("file_id"))
		}
		w.Header().Set("X-File-Name", "%E6%8A%A5%E4%BB%B7%20v2.json")
		http.Redirect(w, r, storage.URL+"/docs/1.json", http.StatusFound)
	}))
	defer apiSrv.Close()

	c := New(apiSrv.URL, apiSrv.Client(), "tok")
	dl, err := c.Download(context.Background(), "/cli/knowledge/file/download", map[string][]string{"file_id": {"f1"}})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer dl.Body.Close()
	body, _ := io.ReadAll(dl.Body)

	if apiAuth != "Bearer tok" {
		t.Errorf("api Authorization = %q, want bearer token", apiAuth)
	}
	if storageAuth != "" {
		t.Errorf("storage got Authorization %q, want none", storageAuth)
	}
	if dl.FileName != "报价 v2.json" {
		t.Errorf("FileName = %q", dl.FileName)
	}
	if !strings.Contains(string(body), "a json file is still file content") {
		t.Errorf("body = %q", body)
	}
	if dl.Size != int64(len(body)) {
		t.Errorf("Size = %d, want %d", dl.Size, len(body))
	}
}

func TestDownload_APIErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":false,"code":442,"message":"no original file","data":null}`))
	}))
	defer srv.Close()

	c := New(srv.URL, srv.Client(), "tok")
	_, err := c.Download(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "no original file") {
		t.Fatalf("err = %v, want API message", err)
	}
}

func TestDownload_Server404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		w.Write([]byte(`{"detail":"Not Found"}`))
	}))
	defer srv.Close()

	c := New(srv.URL, srv.Client(), "tok")
	_, err := c.Download(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v, want HTTP 404", err)
	}
}

func TestDownload_StorageError(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer storage.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/a.pdf", http.StatusFound)
	}))
	defer apiSrv.Close()

	c := New(apiSrv.URL, apiSrv.Client(), "tok")
	_, err := c.Download(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "storage returned HTTP 403") {
		t.Fatalf("err = %v, want storage 403", err)
	}
}
