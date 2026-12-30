package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fengwk/chrome-hub/internal/argspec"
	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/wire"
)

// UploadResult summarizes an idempotent input file upload.
type UploadResult struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	Existed bool   `json:"existed"`
}

// DownloadFile holds an open file handle and metadata ready for http.ServeContent.
type DownloadFile struct {
	File    *os.File
	Info    os.FileInfo
	ETag    string
	RelPath string
}

type fileStat struct {
	size    int64
	mtimeNs int64
}

func sanitizeUploadFilename(raw string) (string, *Error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "file", nil
	}
	if strings.ContainsAny(raw, "/\\\x00") || raw == "." || raw == ".." {
		return "", newError(http.StatusBadRequest, wire.CodeInvalidRequest, fmt.Sprintf("invalid upload filename %q", raw), false)
	}
	if len(raw) > 180 {
		return "", newError(http.StatusBadRequest, wire.CodeInvalidRequest, "upload filename exceeds 180 bytes", false)
	}
	return raw, nil
}

// ensureOutputParentDirs creates parent directories inside workDir for every
// known output path in argv (after verifying each stays inside workDir).
func ensureOutputParentDirs(workDir string, argv []string) *Error {
	for _, p := range argspec.Inspect(argv) {
		if p.Direction != argspec.DirOutput {
			continue
		}
		resolved, envErr := guard.ResolveWorkDirPath(workDir, p.Value)
		if envErr != nil {
			return &Error{HTTPStatus: http.StatusBadRequest, Envelope: *envErr}
		}
		if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
			return newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("prepare output directory: %v", err), false)
		}
	}
	return nil
}

// snapshotWorkDir records regular files under workDir excluding the top-level "in/" directory.
func snapshotWorkDir(workDir string) (map[string]fileStat, error) {
	snap := make(map[string]fileStat)
	err := filepath.WalkDir(workDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		rel, err := filepath.Rel(workDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if rel == "in" || strings.HasPrefix(rel, "in/") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		snap[rel] = fileStat{
			size:    info.Size(),
			mtimeNs: info.ModTime().UnixNano(),
		}
		return nil
	})
	return snap, err
}

// diffArtifacts returns only new or changed files. A path in argv is not proof
// that the command wrote it: an earlier attempt may have left a file there.
func diffArtifacts(workDir string, before map[string]fileStat, argv []string) ([]wire.Artifact, error) {
	after, err := snapshotWorkDir(workDir)
	if err != nil {
		return nil, err
	}

	explicit := make(map[string]struct{})
	for _, p := range argspec.Inspect(argv) {
		if p.Direction != argspec.DirOutput {
			continue
		}
		cleanRel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(p.Value, `\`, "/")))
		explicit[cleanRel] = struct{}{}
	}

	var candidates []string
	for rel, st := range after {
		if _, mapped := explicit[rel]; !mapped && strings.HasPrefix(rel, argspec.ExecOutputPrefix) {
			continue
		}
		if prev, existed := before[rel]; !existed || prev != st {
			candidates = append(candidates, rel)
		}
	}
	slices.Sort(candidates)

	artifacts := make([]wire.Artifact, 0, len(candidates))
	for _, rel := range candidates {
		fullPath, envErr := guard.ResolveWorkDirPath(workDir, rel)
		if envErr != nil {
			continue
		}
		digest, size, err := hashFileSHA256(fullPath)
		if err != nil {
			continue
		}
		artifacts = append(artifacts, wire.Artifact{
			Path:   rel,
			Size:   size,
			SHA256: digest,
		})
	}
	return artifacts, nil
}

func hashFileSHA256(path string) (string, int64, error) {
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

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func writeFileVerified(workDir, digest, filename string, body io.Reader, quotaBytes int64) (UploadResult, *Error) {
	safeName, sErr := sanitizeUploadFilename(filename)
	if sErr != nil {
		return UploadResult{}, sErr
	}
	if err := wire.ValidateSHA256(digest); err != nil {
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}

	relPath := filepath.ToSlash(filepath.Join("in", digest, safeName))
	destDir := filepath.Join(workDir, "in", digest)
	destPath := filepath.Join(destDir, safeName)

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return UploadResult{}, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("create input dir: %v", err), false)
	}

	// Check if identical file is already stored.
	if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() {
		existingHash, existingSize, hashErr := hashFileSHA256(destPath)
		if hashErr == nil && existingHash == digest {
			// Verify caller's payload matches the URL digest too so forged digests fail.
			h := sha256.New()
			if _, copyErr := io.Copy(h, io.LimitReader(body, existingSize+1)); copyErr != nil {
				return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, fmt.Sprintf("read upload body: %v", copyErr), false)
			}
			got := hex.EncodeToString(h.Sum(nil))
			if got != digest {
				return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, fmt.Sprintf("sha256 mismatch: expected %s, got %s", digest, got), false)
			}
			return UploadResult{
				Path:    relPath,
				Size:    existingSize,
				SHA256:  digest,
				Existed: true,
			}, nil
		}
	}

	used := dirSizeBytes(workDir)
	remaining := quotaBytes - used
	if remaining < 0 {
		remaining = 0
	}

	tmpFile, err := os.CreateTemp(destDir, ".upload-*")
	if err != nil {
		return UploadResult{}, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("create temp upload file: %v", err), false)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	h := sha256.New()
	limited := io.LimitReader(body, remaining+1)
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, h), limited)
	if copyErr != nil {
		cleanupTmp()
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, fmt.Sprintf("read upload body: %v", copyErr), false)
	}
	if written > remaining {
		cleanupTmp()
		return UploadResult{}, newError(http.StatusRequestEntityTooLarge, wire.CodeQuotaExceeded,
			fmt.Sprintf("session workdir quota exceeded (%d bytes limit)", quotaBytes), false)
	}

	gotDigest := hex.EncodeToString(h.Sum(nil))
	if gotDigest != digest {
		cleanupTmp()
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest,
			fmt.Sprintf("sha256 mismatch: expected %s, got %s", digest, gotDigest), false)
	}

	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return UploadResult{}, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("close temp upload file: %v", err), false)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return UploadResult{}, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("commit uploaded file: %v", err), false)
	}

	return UploadResult{
		Path:    relPath,
		Size:    written,
		SHA256:  digest,
		Existed: false,
	}, nil
}

func openWorkDirFile(workDir, relPath string) (*DownloadFile, *Error) {
	resolved, envErr := guard.ResolveWorkDirPath(workDir, relPath)
	if envErr != nil {
		return nil, &Error{HTTPStatus: http.StatusBadRequest, Envelope: *envErr}
	}

	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newError(http.StatusNotFound, wire.CodeNotFound, fmt.Sprintf("file %q not found", relPath), false)
		}
		return nil, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("stat file: %v", err), false)
	}
	if !info.Mode().IsRegular() {
		return nil, newError(http.StatusBadRequest, wire.CodePathNotAllowed, fmt.Sprintf("path %q is not a regular file", relPath), false)
	}

	digest, _, err := hashFileSHA256(resolved)
	if err != nil {
		return nil, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("hash file: %v", err), false)
	}

	f, err := os.Open(resolved)
	if err != nil {
		return nil, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("open file: %v", err), false)
	}

	cleanRel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(relPath, `\`, "/")))
	return &DownloadFile{
		File:    f,
		Info:    info,
		ETag:    fmt.Sprintf(`"sha256-%s"`, digest),
		RelPath: cleanRel,
	}, nil
}
