package hubcli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fengwk/chrome-hub/internal/argspec"
	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	maxStdinForwardBytes = 12 * 1024 * 1024 // stays safely under server 16 MiB JSON limit after base64
	downloadMaxAttempts  = 3
)

type transferPlan struct {
	argv           []string
	stdinB64       string
	outputMap      map[string]string // remote workdir relative path -> local destination path
	requiredOutput string            // synchronous command's primary file, if requested
}

// prepareExecTransfer inspects argv via argspec, uploads every local input file
// idempotently, rewrites input/output paths to session-relative paths, and reads
// stdin when --stdin or `script -` is used.
func prepareExecTransfer(
	ctx context.Context,
	client *http.Client,
	cfg ResolvedConfig,
	browserID string,
	argv []string,
	stdin io.Reader,
) (transferPlan, *wire.ErrorEnvelope) {
	plan := transferPlan{
		outputMap: make(map[string]string),
	}

	uploaded := make(map[string]string) // "<sha256>/<safeName>" -> remote rel path
	cmd := argspec.CommandName(argv)
	outDir := argspec.ExecOutputPrefix + rand.Text()
	// Recording spans commands: stop --expect-path must reproduce start's path.
	if cmd == "record" {
		outDir = "out"
	}
	outIdx := 0

	rewritten, err := argspec.Rewrite(argv, func(h argspec.PathArg) (string, error) {
		switch h.Direction {
		case argspec.DirInput:
			return uploadLocalInput(ctx, client, cfg, browserID, h.Value, uploaded)
		case argspec.DirOutput:
			safeName := sanitizeBaseName(h.Value, fmt.Sprintf("output-%d", outIdx))
			remotePath := fmt.Sprintf("%s/%d/%s", outDir, outIdx, safeName)
			if h.FlagName != "--with-screenshot" {
				switch cmd {
				case "screenshot", "pdf", "download", "download-url", "wait":
					plan.requiredOutput = remotePath
				}
			}
			outIdx++
			plan.outputMap[remotePath] = h.Value
			return remotePath, nil
		default:
			return h.Value, nil
		}
	})
	if err != nil {
		var envErr *cliWireError
		if errors.As(err, &envErr) {
			return transferPlan{}, &envErr.env
		}
		env := wire.NewError(wire.CodeInvalidRequest, err.Error(), false)
		return transferPlan{}, &env
	}
	plan.argv = rewritten

	if argspec.UsesStdin(argv) {
		if stdin == nil {
			env := wire.NewError(wire.CodeInvalidRequest, "command expects stdin input, but stdin is unavailable", false)
			return transferPlan{}, &env
		}
		data, readErr := io.ReadAll(io.LimitReader(stdin, maxStdinForwardBytes+1))
		if readErr != nil {
			env := wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("read stdin: %v", readErr), false)
			return transferPlan{}, &env
		}
		if len(data) > maxStdinForwardBytes {
			env := wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("stdin exceeds maximum size (%d bytes)", maxStdinForwardBytes), false)
			return transferPlan{}, &env
		}
		plan.stdinB64 = base64.StdEncoding.EncodeToString(data)
	}

	return plan, nil
}

type cliWireError struct {
	env wire.ErrorEnvelope
}

func (e *cliWireError) Error() string { return e.env.Error }

func uploadLocalInput(
	ctx context.Context,
	client *http.Client,
	cfg ResolvedConfig,
	browserID string,
	localPath string,
	uploaded map[string]string,
) (string, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", &cliWireError{env: wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("open input file %q: %v", localPath, err), false)}
	}
	if !info.Mode().IsRegular() {
		return "", &cliWireError{env: wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("input path %q is not a regular file", localPath), false)}
	}

	digest, size, err := hashLocalFile(localPath)
	if err != nil {
		return "", &cliWireError{env: wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("hash input file %q: %v", localPath, err), false)}
	}

	safeName := sanitizeBaseName(localPath, "file")
	dedupKey := digest + "/" + safeName
	if remotePath, ok := uploaded[dedupKey]; ok {
		return remotePath, nil
	}

	f, err := os.Open(localPath)
	if err != nil {
		return "", &cliWireError{env: wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("open input file %q: %v", localPath, err), false)}
	}
	defer f.Close()

	endpoint := fmt.Sprintf("%s/v1/browsers/%s/sessions/%s/files/in/%s?name=%s",
		cfg.URL,
		url.PathEscape(browserID),
		url.PathEscape(cfg.Session),
		url.PathEscape(digest),
		url.QueryEscape(safeName),
	)
	req, err := newAuthedRequest(ctx, http.MethodPut, endpoint, cfg.Key, f)
	if err != nil {
		return "", &cliWireError{env: wire.NewError(wire.CodeInvalidRequest, err.Error(), false)}
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := client.Do(req)
	if err != nil {
		return "", &cliWireError{env: wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("upload %q failed: %v", localPath, err), true)}
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", &cliWireError{env: decodeServerError(resp.StatusCode, body)}
	}

	var uploadResp struct {
		Path string `json:"path"`
	}
	remotePath := "in/" + digest + "/" + safeName
	if json.Unmarshal(body, &uploadResp) == nil && uploadResp.Path != "" {
		remotePath = uploadResp.Path
	}
	uploaded[dedupKey] = remotePath
	return remotePath, nil
}

// downloadArtifacts fetches every artifact produced by an exec call with Range
// resume, SHA-256 integrity verification, and atomic rename.
func downloadArtifacts(
	ctx context.Context,
	client *http.Client,
	cfg ResolvedConfig,
	browserID string,
	workDir string,
	plan transferPlan,
	artifacts []wire.Artifact,
) *wire.ErrorEnvelope {
	if plan.requiredOutput != "" && !slices.ContainsFunc(artifacts, func(a wire.Artifact) bool {
		return a.Path == plan.requiredOutput
	}) {
		env := wire.NewError(wire.CodeInternalError, "remote command succeeded but the requested output file was not returned", false)
		return &env
	}
	if workDir == "" {
		workDir = "."
	}

	for _, art := range artifacts {
		// Older servers can also return a late download from a different exec.
		if _, mapped := plan.outputMap[art.Path]; !mapped && strings.HasPrefix(art.Path, argspec.ExecOutputPrefix) {
			continue
		}
		destPath, envErr := resolveArtifactDest(workDir, plan.outputMap, art.Path)
		if envErr != nil {
			return envErr
		}
		if dlErr := downloadOneArtifact(ctx, client, cfg, browserID, art, destPath); dlErr != nil {
			return dlErr
		}
	}
	return nil
}

func resolveArtifactDest(workDir string, outputMap map[string]string, remoteRel string) (string, *wire.ErrorEnvelope) {
	if mapped, ok := outputMap[remoteRel]; ok {
		if filepath.IsAbs(mapped) {
			return mapped, nil
		}
		return filepath.Join(workDir, mapped), nil
	}

	// Defense-in-depth: never allow a remote artifact path to escape workDir.
	if envErr := guard.ValidateRelativePathSyntax(remoteRel); envErr != nil {
		return "", envErr
	}
	cleanRel := filepath.FromSlash(filepath.Clean(strings.ReplaceAll(remoteRel, `\`, "/")))
	candidate := filepath.Join(workDir, cleanRel)
	return uniqueUnmappedPath(candidate), nil
}

// uniqueUnmappedPath avoids silently overwriting existing local files for
// unmapped artifacts (e.g., files created inside `script` without explicit CLI mapping).
func uniqueUnmappedPath(path string) string {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return path
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next
		}
	}
	return path
}

func downloadOneArtifact(
	ctx context.Context,
	client *http.Client,
	cfg ResolvedConfig,
	browserID string,
	art wire.Artifact,
	destPath string,
) *wire.ErrorEnvelope {
	// Never promote a previous .part file based on its length alone.
	if art.Size < 0 || wire.ValidateSHA256(art.SHA256) != nil {
		env := wire.NewError(wire.CodeArtifactDownloadFailed, "invalid artifact size or sha256", false)
		return &env
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		env := wire.NewError(wire.CodeInternalError, fmt.Sprintf("create parent dir for %q: %v", destPath, err), false)
		return &env
	}

	partPath := destPath + ".part"
	escapedPath := escapeRelativeURLPath(art.Path)
	endpoint := fmt.Sprintf("%s/v1/browsers/%s/sessions/%s/files/%s",
		cfg.URL,
		url.PathEscape(browserID),
		url.PathEscape(cfg.Session),
		escapedPath,
	)

	var lastErr wire.ErrorEnvelope
	for attempt := 0; attempt < downloadMaxAttempts; attempt++ {
		var offset int64
		if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() {
			if art.Size > 0 && st.Size() > 0 && st.Size() < art.Size {
				offset = st.Size()
			} else if art.Size > 0 && st.Size() == art.Size {
				if verifyPartAndCommit(partPath, destPath, art) == nil {
					return nil
				}
				_ = os.Remove(partPath)
			} else {
				_ = os.Remove(partPath)
			}
		}

		req, err := newAuthedRequest(ctx, http.MethodGet, endpoint, cfg.Key, nil)
		if err != nil {
			env := wire.NewError(wire.CodeInvalidRequest, err.Error(), false)
			return &env
		}
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			req.Header.Set("If-Range", fmt.Sprintf(`"sha256-%s"`, art.SHA256))
		}

		resp, err := client.Do(req)
		if err != nil {
			lastErr = wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("download artifact %q: %v", art.Path, err), true)
			continue
		}

		writeErr := func() error {
			defer resp.Body.Close()

			if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				_ = os.Remove(partPath)
				return errRetryDownload
			}
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				lastErr = decodeServerError(resp.StatusCode, body)
				return errFatalDownload
			}

			flags := os.O_CREATE | os.O_WRONLY
			if resp.StatusCode == http.StatusPartialContent && offset > 0 {
				flags |= os.O_APPEND
			} else {
				flags |= os.O_TRUNC
			}
			f, err := os.OpenFile(partPath, flags, 0o644)
			if err != nil {
				lastErr = wire.NewError(wire.CodeInternalError, fmt.Sprintf("open part file %q: %v", partPath, err), false)
				return errFatalDownload
			}
			_, copyErr := io.Copy(f, resp.Body)
			closeErr := f.Close()
			if copyErr != nil {
				lastErr = wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("read artifact %q: %v", art.Path, copyErr), true)
				return errRetryDownload
			}
			if closeErr != nil {
				lastErr = wire.NewError(wire.CodeInternalError, fmt.Sprintf("close part file %q: %v", partPath, closeErr), false)
				return errFatalDownload
			}
			return nil
		}()

		if errors.Is(writeErr, errFatalDownload) {
			return &lastErr
		}
		if errors.Is(writeErr, errRetryDownload) {
			continue
		}

		// Verify size and SHA-256 before atomic rename.
		if err := verifyPartAndCommit(partPath, destPath, art); err != nil {
			_ = os.Remove(partPath)
			lastErr = wire.NewError(wire.CodeInternalError, fmt.Sprintf("verify artifact %q: %v", art.Path, err), true)
			continue
		}
		return nil
	}

	if lastErr.Code == "" {
		lastErr = wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("failed to download artifact %q", art.Path), true)
	}
	return &lastErr
}

var (
	errRetryDownload = errors.New("retry download")
	errFatalDownload = errors.New("fatal download")
)

func verifyPartAndCommit(partPath, destPath string, art wire.Artifact) error {
	got, size, err := hashLocalFile(partPath)
	if err != nil {
		return err
	}
	if size != art.Size || got != art.SHA256 {
		return fmt.Errorf("artifact size or sha256 mismatch")
	}
	return os.Rename(partPath, destPath)
}

func sanitizeBaseName(rawPath, fallback string) string {
	norm := strings.ReplaceAll(rawPath, `\`, "/")
	base := filepath.Base(norm)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\\x00") {
		return fallback
	}
	if len(base) > 180 {
		ext := filepath.Ext(base)
		if len(ext) > 20 {
			ext = ""
		}
		base = base[:180-len(ext)] + ext
	}
	return base
}

func hashLocalFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func escapeRelativeURLPath(rel string) string {
	parts := strings.Split(strings.ReplaceAll(rel, `\`, "/"), "/")
	escaped := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		escaped = append(escaped, url.PathEscape(p))
	}
	return strings.Join(escaped, "/")
}

func decodeServerError(status int, body []byte) wire.ErrorEnvelope {
	var env wire.ErrorEnvelope
	if json.Unmarshal(body, &env) == nil && env.Code != "" {
		return env
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = fmt.Sprintf("hub returned HTTP %d", status)
	}
	return wire.NewError(wire.CodeInternalError, msg, status >= 500)
}
