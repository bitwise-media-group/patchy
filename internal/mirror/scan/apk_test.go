// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scan

import (
	"archive/tar"
	"bytes"
	"reflect"
	"testing"
)

// installedDB is an apk installed database: one Alpine package (with its
// aports commit), one vendor package (without), and a virtual package.
const installedDB = `C:Q1abc=
P:musl
V:1.2.5-r1
A:x86_64
o:musl
c:7f2b1e4a0e4b1a5c2c1d9e8f7a6b5c4d3e2f1a0b
F:lib
R:ld-musl-x86_64.so.1

C:Q1def=
P:nginx
V:1.31.5-r1
A:x86_64
o:nginx
m:NGINX Packaging <nginx-packaging@f5.com>
F:usr/sbin
R:nginx

C:Q1ghi=
P:.build-deps
V:20260101.000000
A:noarch
D:gcc make
`

func TestParseApkInstalled(t *testing.T) {
	want := []apkPackage{
		{Name: "musl", Version: "1.2.5-r1", Commit: "7f2b1e4a0e4b1a5c2c1d9e8f7a6b5c4d3e2f1a0b", Files: true},
		{Name: "nginx", Version: "1.31.5-r1", Files: true},
		{Name: ".build-deps", Version: "20260101.000000"},
	}
	tests := []struct {
		name string
		db   string
		want []apkPackage
	}{
		{"trailing newline", installedDB, want},
		{"no trailing newline", installedDB[:len(installedDB)-1], want},
		{"crlf and extra blank lines", "\r\n\r\nP:a\r\nV:1-r0\r\nR:x\r\n\r\n\r\nP:b\r\nV:2-r0\r\n", []apkPackage{
			{Name: "a", Version: "1-r0", Files: true},
			{Name: "b", Version: "2-r0"},
		}},
		{"empty", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseApkInstalled([]byte(tt.db)); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseApkInstalled =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestVendorPackages(t *testing.T) {
	got := vendorPackages(parseApkInstalled([]byte(installedDB)))
	// musl has an aports commit; .build-deps is virtual (installs no file).
	if len(got) != 1 || got[0].Name != "nginx" {
		t.Errorf("vendorPackages = %+v, want nginx alone", got)
	}
}

func TestUpstreamVersion(t *testing.T) {
	tests := []struct{ in, want string }{
		{"1.31.5-r1", "1.31.5"},
		{"1.31.5-r12", "1.31.5"},
		{"1.2_p3", "1.2_p3"},
		{"1.2_p3-r0", "1.2_p3"},
		{"2.0", "2.0"},
		{"1.0-rc1", "1.0-rc1"},
	}
	for _, tt := range tests {
		if got := upstreamVersion(tt.in); got != tt.want {
			t.Errorf("upstreamVersion(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// tarOf builds a tar stream of regular files (and one symlink when a name
// maps to "->target").
func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if len(body) > 2 && body[:2] == "->" {
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: body[2:]}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	// Trailing padding past the end-of-archive marker, as exporters write.
	buf.Write(make([]byte, 1024))
	return buf.Bytes()
}

func TestReadApkDB(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		wantDB   string
		wantPath string
	}{
		{"lib", map[string]string{"etc/os-release": "x", "lib/apk/db/installed": "P:a\n"}, "P:a\n", "/lib/apk/db/installed"},
		{"usr lib", map[string]string{"usr/lib/apk/db/installed": "P:b\n"}, "P:b\n", "/usr/lib/apk/db/installed"},
		{"leading dot slash", map[string]string{"./lib/apk/db/installed": "P:c\n"}, "P:c\n", "/lib/apk/db/installed"},
		{"leading slash", map[string]string{"/usr/lib/apk/db/installed": "P:d\n"}, "P:d\n", "/usr/lib/apk/db/installed"},
		{"usr-merged symlink", map[string]string{
			"lib/apk/db/installed":     "->../../../usr/lib/apk/db/installed",
			"usr/lib/apk/db/installed": "P:e\n",
		}, "P:e\n", "/usr/lib/apk/db/installed"},
		{"absent", map[string]string{"etc/debian_version": "12"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := bytes.NewReader(tarOf(t, tt.files))
			db, path, err := readApkDB(r)
			if err != nil {
				t.Fatalf("readApkDB: %v", err)
			}
			if string(db) != tt.wantDB || path != tt.wantPath {
				t.Errorf("readApkDB = %q at %q, want %q at %q", db, path, tt.wantDB, tt.wantPath)
			}
			if r.Len() != 0 {
				t.Errorf("readApkDB left %d bytes unread; the exporter would block", r.Len())
			}
		})
	}
	if _, _, err := readApkDB(bytes.NewReader([]byte("not a tar stream, but long enough to fail the header read" +
		string(make([]byte, 512))))); err == nil {
		t.Error("readApkDB of a corrupt stream should fail")
	}
}
