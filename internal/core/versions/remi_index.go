package versions

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

func (f *Finder) fetchRemiPackages(ctx context.Context, indexURL string) (map[string]bool, error) {
	data, err := f.get(ctx, indexURL)
	if err != nil {
		return nil, err
	}
	var index struct {
		Data []struct {
			Type     string `xml:"type,attr"`
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &index); err != nil {
		return nil, err
	}
	for _, item := range index.Data {
		if item.Type == "primary" {
			href := item.Location.Href
			if _, ok := strings.CutPrefix(href, "repodata/"); !ok || strings.Contains(href, "..") {
				return nil, errors.New("unexpected Remi package metadata path")
			}
			root := strings.TrimSuffix(indexURL, "repodata/repomd.xml")
			path, err := url.JoinPath(root, href)
			if err != nil {
				return nil, err
			}
			return f.readRemiPrimary(ctx, path)
		}
	}
	return nil, errors.New("missing Remi package metadata")
}

func (f *Finder) readRemiPrimary(ctx context.Context, path string) (map[string]bool, error) {
	body, err := f.get(ctx, path)
	if err != nil {
		return nil, err
	}
	var input io.Reader = bytes.NewReader(body)
	switch {
	case strings.HasSuffix(path, ".gz"):
		dec, err := gzip.NewReader(input)
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		input = dec
	case strings.HasSuffix(path, ".zst"):
		dec, err := zstd.NewReader(input, zstd.WithDecoderMaxMemory(64<<20))
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		input = dec
	case strings.HasSuffix(path, ".xz"):
		dec, err := (xz.ReaderConfig{DictCap: 64 << 20}).NewReader(input)
		if err != nil {
			return nil, err
		}
		input = dec
	case !strings.HasSuffix(path, ".xml"):
		return nil, fmt.Errorf("unsupported Remi package metadata compression: %s", path)
	}
	decoder := xml.NewDecoder(input)
	packages := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		element, ok := token.(xml.StartElement)
		if !ok || element.Name.Local != "package" {
			continue
		}
		var entry struct {
			Name string `xml:"name"`
		}
		if err := decoder.DecodeElement(&entry, &element); err != nil {
			return nil, err
		}
		if entry.Name != "" {
			packages[entry.Name] = true
		}
	}
	if len(packages) == 0 {
		return nil, errors.New("empty Remi package metadata")
	}
	return packages, nil
}
