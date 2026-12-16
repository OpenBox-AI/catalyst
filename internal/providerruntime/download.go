package providerruntime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var errDownloadHost = errors.New("the download is outside its approved servers")

func allowedURL(addr *url.URL, hosts []string) bool {
	return addr.Scheme == "https" && addr.User == nil && addr.Fragment == "" &&
		addr.Host != "" && slices.Contains(hosts, addr.Host)
}

func download(ctx context.Context, transport http.RoundTripper, source Source, dest string, progress func(int64, int64) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil || !allowedURL(req.URL, source.AllowedHosts) {
		return errDownloadHost
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{
		Transport: transport,
		Timeout:   30 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || !allowedURL(req.URL, source.AllowedHosts) {
				return errDownloadHost
			}
			return nil
		},
	}
	response, err := client.Do(req)
	if err != nil {
		// Redirected CDN URLs may carry temporary credentials.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errDownloadHost) {
			return errDownloadHost
		}
		return errors.New("couldn't reach the download server. Check your connection and try again")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the download server returned HTTP %d. Try again", response.StatusCode)
	}
	if response.ContentLength >= 0 && response.ContentLength != source.Size {
		return errors.New("the download has an unexpected size")
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return errors.New("the download has an unexpected encoding")
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	defer out.Close()

	digest := sha256.New()
	var received int64
	last := time.Time{}
	writer := io.MultiWriter(out, digest)
	reader := io.LimitReader(response.Body, source.Size+1)
	buf := make([]byte, 256<<10)
	for {
		n, readErr := reader.Read(buf)
		received += int64(n)
		if received > source.Size {
			return errors.New("the download exceeded its expected size")
		}
		if _, err := writer.Write(buf[:n]); err != nil {
			return err
		}
		if progress != nil && n > 0 && (received == source.Size || time.Since(last) >= 150*time.Millisecond) {
			if err := progress(received, source.Size); err != nil {
				return err
			}
			last = time.Now()
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("the download was interrupted. Try again")
		}
	}
	if received != source.Size {
		return errors.New("the download ended before all bytes were received")
	}
	if hex.EncodeToString(digest.Sum(nil)) != source.SHA256 {
		return errors.New("OpenBox couldn't verify the download")
	}
	return out.Close()
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

func unpack(ctx context.Context, archive, output string) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	compressed, err := gzip.NewReader(contextReader{ctx, in})
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	seen := map[string]bool{}
	casing := map[string]string{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			// Check the gzip trailer even when tar stopped at its own EOF.
			_, err := io.Copy(io.Discard, compressed)
			return err
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
			return errors.New("invalid agent archive path")
		}
		for part := name; part != "."; part = path.Dir(part) {
			key := strings.ToLower(part)
			if !filepath.IsLocal(filepath.FromSlash(part)) || (casing[key] != "" && casing[key] != part) {
				return errors.New("conflicting agent archive path")
			}
			casing[key] = part
		}
		for component := range strings.SplitSeq(name, "/") {
			if strings.TrimRight(component, " .") != component {
				return errors.New("invalid agent archive path")
			}
		}
		if seen[name] {
			return errors.New("duplicate agent archive path")
		}
		seen[name] = true
		target := filepath.Join(output, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			if err := unpackFile(target, header.Mode, contextReader{ctx, reader}); err != nil {
				return err
			}
		default:
			return errors.New("unexpected agent archive entry type")
		}
	}
}

func unpackFile(target string, archiveMode int64, reader io.Reader) error {
	mode := os.FileMode(0o600)
	if archiveMode&0o111 != 0 {
		mode = 0o700
	}
	file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, reader)
	return errors.Join(err, file.Close())
}
