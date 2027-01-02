package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseCatalogJSON(t *testing.T) {
	tests := []struct {
		name    string
		json    string
		want    catalogJSON
		wantErr string
	}{
		{name: "full", json: `{"schemaVersion": 1, "title": "Neuro", "description": "d", "appJsonUrl": "apps.json",
			"downloadUrls": ["https://a.example/{file}", "http://localhost:8080/{file}"], "passEnv": ["PGHOST", "WEBAPI_URL"]}`,
			want: catalogJSON{SchemaVersion: 1, Title: "Neuro", Description: "d", AppJSONURL: "apps.json",
				DownloadURLs: []string{"https://a.example/{file}", "http://localhost:8080/{file}"},
				PassEnv:      []string{"PGHOST", "WEBAPI_URL"}}},
		{name: "passEnv policy-disallowed name still parses", json: `{"schemaVersion": 1, "appJsonUrl": "a", "passEnv": ["PGHOST", "PGPASSWORD"]}`,
			want: catalogJSON{SchemaVersion: 1, AppJSONURL: "a", PassEnv: []string{"PGHOST", "PGPASSWORD"}}},
		{name: "passEnv invalid env name", json: `{"schemaVersion": 1, "appJsonUrl": "a", "passEnv": ["1BAD"]}`,
			wantErr: `passEnv "1BAD" must be an environment variable name`},
		{name: "passEnv hyphenated name", json: `{"schemaVersion": 1, "appJsonUrl": "a", "passEnv": ["PG-HOST"]}`,
			wantErr: `passEnv "PG-HOST" must be an environment variable name`},
		{name: "passEnv control character", json: `{"schemaVersion": 1, "appJsonUrl": "a", "passEnv": ["PG\u001b[31mHOST"]}`,
			wantErr: `passEnv "PGHOST" must be an environment variable name`},
		{name: "passEnv wrong type", json: `{"schemaVersion": 1, "appJsonUrl": "a", "passEnv": "PGHOST"}`,
			wantErr: "cannot unmarshal string"},
		{name: "module catalog with passEnv", json: `{"schemaVersion": 2, "init": "/i", "appJsonUrl": "a", "passEnv": ["PGHOST"]}`,
			wantErr: "a module catalog has no passEnv"},
		{name: "other keys ignored", json: `{"schemaVersion": 1, "appJsonUrl": "a", "downloadUrls": ["https://a.example/{file}"], "registry": "x"}`,
			want: catalogJSON{SchemaVersion: 1, AppJSONURL: "a", DownloadURLs: []string{"https://a.example/{file}"}}},
		{name: "no schemaVersion", json: `{"appJsonUrl": "a", "downloadUrls": ["https://a.example/{file}"]}`,
			wantErr: "schemaVersion must be 1"},
		{name: "newer schemaVersion", json: `{"schemaVersion": 3}`, wantErr: "schemaVersion 3 needs a newer sciget"},
		{name: "module catalog", json: `{"schemaVersion": 2, "init": "/cvmfs/x/init/bash", "appJsonUrl": "apps.json"}`,
			want: catalogJSON{SchemaVersion: 2, Init: "/cvmfs/x/init/bash", AppJSONURL: "apps.json"}},
		{name: "init in version 1", json: `{"schemaVersion": 1, "init": "/cvmfs/x/init/bash"}`, wantErr: "init needs schemaVersion 2"},
		{name: "version 2 without init", json: `{"schemaVersion": 2, "appJsonUrl": "apps.json"}`, wantErr: "schemaVersion 2 needs init"},
		{name: "module catalog without apps", json: `{"schemaVersion": 2, "init": "/i"}`, wantErr: "a module catalog needs appJsonUrl"},
		{name: "module catalog with mirrors", json: `{"schemaVersion": 2, "init": "/i", "appJsonUrl": "a", "downloadUrls": ["https://x/{file}"]}`,
			wantErr: "a module catalog has no downloadUrls"},
		{name: "relative init", json: `{"schemaVersion": 2, "init": "init/bash", "appJsonUrl": "a"}`, wantErr: "must be an absolute path"},
		{name: "init with ..", json: `{"schemaVersion": 2, "init": "/cvmfs/../tmp/x", "appJsonUrl": "a"}`, wantErr: "must be a clean path"},
		{name: "init with a trailing slash", json: `{"schemaVersion": 2, "init": "/cvmfs/x/", "appJsonUrl": "a"}`, wantErr: "must be a clean path"},
		{name: "init with a control character", json: `{"schemaVersion": 2, "init": "/cvmfs/x\u001b[2J", "appJsonUrl": "a"}`,
			wantErr: "has a control character"},
		{name: "an empty catalog", json: `{"schemaVersion": 1, "title": "Soon"}`,
			want: catalogJSON{SchemaVersion: 1, Title: "Soon"}},
		{name: "an empty appJsonUrl is an empty catalog", json: `{"schemaVersion": 1, "appJsonUrl": ""}`,
			want: catalogJSON{SchemaVersion: 1}},
		{name: "a null appJsonUrl is an empty catalog", json: `{"schemaVersion": 1, "appJsonUrl": null}`,
			want: catalogJSON{SchemaVersion: 1}},
		{name: "an empty catalog with mirrors", json: `{"schemaVersion": 1, "downloadUrls": ["https://a.example/{file}"]}`,
			want: catalogJSON{SchemaVersion: 1, DownloadURLs: []string{"https://a.example/{file}"}}},
		{name: "an empty catalog with a bad mirror", json: `{"schemaVersion": 1, "downloadUrls": ["https://a.example/"]}`,
			wantErr: "must contain {file} exactly once"},
		{name: "a share-only catalog", json: `{"schemaVersion": 1, "appJsonUrl": "a"}`,
			want: catalogJSON{SchemaVersion: 1, AppJSONURL: "a"}},
		{name: "empty downloadUrls", json: `{"schemaVersion": 1, "appJsonUrl": "a", "downloadUrls": []}`,
			want: catalogJSON{SchemaVersion: 1, AppJSONURL: "a", DownloadURLs: []string{}}},
		{name: "{file} twice", json: `{"schemaVersion": 1, "appJsonUrl": "a", "downloadUrls": ["https://a.example/{file}/{file}"]}`,
			wantErr: `download URL "https://a.example/{file}/{file}" must contain {file} exactly once`},
		{name: "plain http to another machine", json: `{"schemaVersion": 1, "appJsonUrl": "a", "downloadUrls": ["http://a.example/{file}"]}`,
			wantErr: "must use https"},
		{name: "not an object", json: `[]`, wantErr: "cannot unmarshal array"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCatalogJSON([]byte(tt.json))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.SchemaVersion != tt.want.SchemaVersion || got.Title != tt.want.Title || got.Description != tt.want.Description ||
				got.AppJSONURL != tt.want.AppJSONURL || !slices.Equal(got.DownloadURLs, tt.want.DownloadURLs) ||
				!slices.Equal(got.PassEnv, tt.want.PassEnv) || got.Init != tt.want.Init {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveLink(t *testing.T) {
	local := filepath.Join(t.TempDir(), "cat", "catalog.json")
	tests := []struct {
		name    string
		base    string
		ref     string
		want    string
		wantErr string
	}{
		{name: "relative to a URL", base: "https://a.example/neuro/catalog.json", ref: "apps.json",
			want: "https://a.example/neuro/apps.json"},
		{name: "up from a URL", base: "https://a.example/neuro/catalog.json", ref: "../microscopy/apps.json",
			want: "https://a.example/microscopy/apps.json"},
		{name: "rooted on a URL's host", base: "https://a.example/neuro/catalog.json", ref: "/apps.json",
			want: "https://a.example/apps.json"},
		{name: "absolute from a URL", base: "https://a.example/catalog.json", ref: "https://b.example/apps.json",
			want: "https://b.example/apps.json"},
		{name: "relative to a local file", base: local, ref: "apps.json", want: filepath.Join(filepath.Dir(local), "apps.json")},
		{name: "absolute URL from a local file", base: local, ref: "https://b.example/apps.json",
			want: "https://b.example/apps.json"},
		{name: "absolute path from a local file", base: local, ref: filepath.Join(filepath.Dir(local), "x.json"),
			want: filepath.Join(filepath.Dir(local), "x.json")},
		{name: "plain http from a URL", base: "https://a.example/catalog.json", ref: "http://b.example/apps.json",
			wantErr: "must use https"},
		{name: "credentials", base: "https://a.example/catalog.json", ref: "https://u:p@b.example/apps.json",
			wantErr: "must not contain"},
		{name: "a drive path from a URL stays a URL", base: "https://a.example/catalog.json", ref: "C:/tmp/apps.json",
			wantErr: "must start with https://"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveLink(tt.base, tt.ref)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadLink(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.json")
	large := filepath.Join(dir, "large.json")
	if err := os.WriteFile(small, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, make([]byte, maxSize+1), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest.json" {
			http.Redirect(w, r, "/release/catalog.json", http.StatusFound)
			return
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	tests := []struct {
		name     string
		link     string
		wantBase string
		wantErr  string
	}{
		{name: "local file", link: small, wantBase: small},
		{name: "local file over the cap", link: large, wantErr: "is larger than max_catalog_size (1024 bytes)"},
		{name: "missing local file", link: filepath.Join(dir, "none.json"), wantErr: "reading catalog: open "},
		{name: "URL", link: srv.URL + "/catalog.json", wantBase: srv.URL + "/catalog.json"},
		{name: "base is where a redirect ends", link: srv.URL + "/latest.json", wantBase: srv.URL + "/release/catalog.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := readLink(srv.Client(), tt.link, maxSize, nil)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(file.data) != "{}" || file.base != tt.wantBase {
				t.Errorf("got %q, %q, want %q, %q", file.data, file.base, "{}", tt.wantBase)
			}
		})
	}
}

func TestOnceReader(t *testing.T) {
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets++
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	read := onceReader(srv.Client(), maxSize)
	for range 3 {
		if _, err := read(srv.URL+"/domains.json", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := read(srv.URL+"/apps.json", nil); err != nil {
		t.Fatal(err)
	}
	if gets != 2 {
		t.Errorf("server saw %d requests, want 2", gets)
	}
}

func TestOnceReaderConcurrent(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		time.Sleep(20 * time.Millisecond) // so the other readers find it unfinished
		w.Write([]byte(r.URL.Path))
	}))
	defer srv.Close()
	read := onceReader(srv.Client(), maxSize)
	var wg sync.WaitGroup
	for i := range 20 {
		path := []string{"/a.json", "/b.json"}[i%2]
		wg.Go(func() {
			if file, err := read(srv.URL+path, nil); err != nil || string(file.data) != path {
				t.Errorf("read %s = %q, %v", path, file.data, err)
			}
		})
	}
	wg.Wait()
	if n := gets.Load(); n != 2 {
		t.Errorf("server saw %d requests, want one for each link", n)
	}
}
