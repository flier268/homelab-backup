package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"testing"
	"time"
)

// entry is one archive member. mode is used as is (the zero value is a real
// mode 0), so the helpers below set the defaults.
type entry struct {
	name  string
	typ   byte
	data  string
	link  string
	mode  int64
	mtime time.Time
}

// file is a regular member with mode 0755, like release_archive() in
// tests/test_upgrade.py.
func file(name, data string) entry {
	return entry{name: name, typ: tar.TypeReg, data: data, mode: 0o755}
}

func symlink(name, target string) entry {
	return entry{name: name, typ: tar.TypeSymlink, link: target, mode: 0o755}
}

func hardlink(name, target string) entry {
	return entry{name: name, typ: tar.TypeLink, link: target, mode: 0o644}
}

func dir(name string) entry {
	return entry{name: name, typ: tar.TypeDir, mode: 0o755}
}

func special(name string, typ byte) entry {
	return entry{name: name, typ: typ, mode: 0o644}
}

func (e entry) withMode(mode int64) entry { e.mode = mode; return e }

func (e entry) withTime(t time.Time) entry { e.mtime = t; return e }

// tarGz builds a gzip-compressed tar archive.
func tarGz(t testing.TB, entries ...entry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zw := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := &tar.Header{
			Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link,
			ModTime: e.mtime, Format: tar.FormatPAX,
		}
		if e.typ == tar.TypeReg {
			hdr.Size = int64(len(e.data))
		}
		if e.typ == tar.TypeXGlobalHeader {
			hdr.PAXRecords = map[string]string{"comment": "0123456789abcdef"}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// releaseArchive is release_archive(version, members). A nil members slice
// means the default install.sh only.
func releaseArchive(t testing.TB, version string, members []entry) []byte {
	t.Helper()
	root := "homelab-backup-" + version
	if members == nil {
		members = []entry{file(root+"/install.sh", "#!/bin/bash\n")}
	}
	return tarGz(t, members...)
}

// checksums is checksums(archive, version).
func checksums(archive []byte, version string) []byte {
	digest := sha256.Sum256(archive)
	return []byte(fmt.Sprintf("%s  homelab-backup-%s.tar.gz\n", hex.EncodeToString(digest[:]), version))
}

// tarGzOwned builds an archive with one file carrying owner information.
func tarGzOwned(t testing.TB, name string, uid, gid int, uname, gname string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zw := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(zw)
	hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1,
		Uid: uid, Gid: gid, Uname: uname, Gname: gname}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte("x"))
	tw.Close()
	zw.Close()
	return buffer.Bytes()
}

func gunzip(t testing.TB, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// tarGzRaw gzips raw bytes (a possibly truncated tar stream).
func tarGzRaw(t testing.TB, raw []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zw := gzip.NewWriter(&buffer)
	zw.Write(raw)
	zw.Close()
	return buffer.Bytes()
}
