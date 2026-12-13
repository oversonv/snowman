package spkg

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const MaxSpkgSize = int64(256 << 20)
const MaxPayloadSize = int64(512 << 20)

var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

func IsSpkg(raw []byte) bool {
	return len(raw) >= 4 && bytes.Equal(raw[:4], zstdMagic)
}

type entry struct {
	name  string
	mode  uint32
	data  []byte
	link  string
	isDir bool
}

func ToZip(ctx context.Context, raw []byte) ([]byte, error) {
	if !IsSpkg(raw) {
		return nil, fmt.Errorf("unsupported snowpkg archive: missing zstd magic")
	}
	if int64(len(raw)) > MaxSpkgSize {
		return nil, fmt.Errorf("snowpkg archive exceeds size limit")
	}
	reader, err := zstd.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid zstd snowpkg archive: %w", err)
	}
	defer reader.Close()
	tarBytes, err := io.ReadAll(io.LimitReader(reader, MaxPayloadSize+1))
	if err != nil {
		return nil, fmt.Errorf("snowpkg decompression failed: %w", err)
	}
	if int64(len(tarBytes)) > MaxPayloadSize {
		return nil, fmt.Errorf("snowpkg payload exceeds size limit")
	}
	entries, formatVersion, err := readTar(tarBytes)
	if err != nil {
		return nil, err
	}
	if formatVersion != "SPKG/2" {
		return nil, fmt.Errorf("unsupported snowpkg format version %q", formatVersion)
	}
	var output bytes.Buffer
	zw := zip.NewWriter(&output)
	for _, e := range entries {
		if e.name == "format-version" {
			continue
		}
		header := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.isDir {
			header.Name = strings.TrimSuffix(e.name, "/") + "/"
			header.Method = zip.Store
			header.SetMode(os.ModeDir | os.FileMode(e.mode&0o777))
			if _, err := zw.CreateHeader(header); err != nil {
				return nil, err
			}
			continue
		}
		if e.link != "" {
			header.SetMode(os.ModeSymlink | 0o777)
			w, err := zw.CreateHeader(header)
			if err != nil {
				return nil, err
			}
			if _, err := w.Write([]byte(e.link)); err != nil {
				return nil, err
			}
			continue
		}
		header.SetMode(os.FileMode(e.mode & 0o777))
		w, err := zw.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func readTar(raw []byte) ([]entry, string, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	entries := []entry{}
	formatVersion := ""
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("invalid snowpkg tar archive: %w", err)
		}
		name := path.Clean("/" + strings.TrimPrefix(header.Name, "./"))
		name = strings.TrimPrefix(name, "/")
		if name == "" || name == "." {
			continue
		}
		if strings.HasPrefix(name, "../") || name == ".." {
			return nil, "", fmt.Errorf("unsafe snowpkg path %q", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			entries = append(entries, entry{name: name, mode: uint32(header.FileInfo().Mode().Perm()), isDir: true})
		case tar.TypeSymlink:
			entries = append(entries, entry{name: name, mode: uint32(header.FileInfo().Mode().Perm()), link: header.Linkname})
		case tar.TypeReg, tar.TypeRegA:
			content, err := io.ReadAll(io.LimitReader(tr, MaxPayloadSize+1))
			if err != nil {
				return nil, "", err
			}
			if name == "format-version" {
				formatVersion = strings.TrimSpace(string(content))
				continue
			}
			entries = append(entries, entry{name: name, mode: uint32(header.FileInfo().Mode().Perm()), data: content})
		default:
			return nil, "", fmt.Errorf("unsupported snowpkg entry type for %q", name)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries, formatVersion, nil
}
