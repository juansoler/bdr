package proxmox

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// BackupDirStorage backs up files in a directory storage (ISOs, templates,
// snippets, raw files) as a tar.zst archive plus a per-file SHA-256 index.
// When prevIndex is provided, unchanged files are skipped from the new tar.zst
// and marked Unchanged in the index.
func BackupDirStorage(ctx context.Context, env Env, storage StorageInfo, destDir, jobID string, prevIndex map[string]FileHashEntry) (*DirBackupEntry, error) {
	env = env.withDefaults()
	if strings.TrimSpace(storage.Path) == "" {
		return nil, fmt.Errorf("storage %s has empty path", storage.Name)
	}
	if jobID == "" {
		jobID = env.Now().Format("20060102-150405")
	}

	dirsDir := filepath.Join(destDir, "dirs")
	if err := os.MkdirAll(dirsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create dirs backup directory: %w", err)
	}

	var relFiles []string
	err := filepath.WalkDir(storage.Path, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		info, lerr := os.Lstat(path)
		if lerr != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(storage.Path, path)
		if rerr != nil {
			return rerr
		}
		relFiles = append(relFiles, rel)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk storage %s (%s): %w", storage.Name, storage.Path, err)
	}
	sort.Strings(relFiles)

	archiveName := fmt.Sprintf("%s-%s.tar.zst", sanitizePathSegment(storage.Name), sanitizePathSegment(jobID))
	archiveFinal := filepath.Join(dirsDir, archiveName)
	archiveTmp := archiveFinal + ".bdr-tmp"

	f, err := os.OpenFile(archiveTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, h)}
	zw, err := zstd.NewWriter(cw)
	if err != nil {
		_ = os.Remove(archiveTmp)
		return nil, err
	}
	tw := tar.NewWriter(zw)

	var entries []FileHashEntry
	packedCount := 0
	for _, rel := range relFiles {
		if ctx.Err() != nil {
			_ = tw.Close()
			_ = zw.Close()
			_ = os.Remove(archiveTmp)
			return nil, ctx.Err()
		}
		fullPath := filepath.Join(storage.Path, rel)
		slashRel := filepath.ToSlash(rel)
		sum, size, serr := sha256File(fullPath)
		if serr != nil {
			_ = tw.Close()
			_ = zw.Close()
			_ = os.Remove(archiveTmp)
			return nil, fmt.Errorf("hash %s: %w", fullPath, serr)
		}
		info, _ := os.Stat(fullPath)
		var modUnix int64
		var mode int64 = 0o644
		if info != nil {
			modUnix = info.ModTime().Unix()
			mode = int64(info.Mode().Perm())
		}

		fh := FileHashEntry{
			RelPath:   slashRel,
			SizeBytes: size,
			ModTime:   modUnix,
			SHA256:    sum,
		}
		if prev, ok := prevIndex[slashRel]; ok && prev.SHA256 == sum && prev.SizeBytes == size {
			fh.Unchanged = true
			entries = append(entries, fh)
			continue
		}

		srcF, oerr := os.Open(fullPath)
		if oerr != nil {
			_ = tw.Close()
			_ = zw.Close()
			_ = os.Remove(archiveTmp)
			return nil, oerr
		}
		hdr := &tar.Header{
			Name:    slashRel,
			Mode:    mode,
			Size:    size,
			ModTime: info.ModTime(),
		}
		if werr := tw.WriteHeader(hdr); werr != nil {
			_ = srcF.Close()
			_ = tw.Close()
			_ = zw.Close()
			_ = os.Remove(archiveTmp)
			return nil, werr
		}
		if _, cerr := io.Copy(tw, srcF); cerr != nil {
			_ = srcF.Close()
			_ = tw.Close()
			_ = zw.Close()
			_ = os.Remove(archiveTmp)
			return nil, cerr
		}
		_ = srcF.Close()
		packedCount++
		entries = append(entries, fh)
	}

	if err := tw.Close(); err != nil {
		_ = zw.Close()
		_ = os.Remove(archiveTmp)
		return nil, err
	}
	if err := zw.Close(); err != nil {
		_ = os.Remove(archiveTmp)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = os.Remove(archiveTmp)
		return nil, err
	}
	_ = f.Close()

	var relArtifact, archiveSHA string
	var archiveSize int64
	if packedCount > 0 {
		if err := os.Rename(archiveTmp, archiveFinal); err != nil {
			_ = os.Remove(archiveTmp)
			return nil, err
		}
		r, _ := filepath.Rel(destDir, archiveFinal)
		relArtifact = filepath.ToSlash(r)
		archiveSHA = hex.EncodeToString(h.Sum(nil))
		archiveSize = cw.n
	} else {
		_ = os.Remove(archiveTmp)
	}

	indexName := fmt.Sprintf("%s-%s.files.json", sanitizePathSegment(storage.Name), sanitizePathSegment(jobID))
	indexPath := filepath.Join(dirsDir, indexName)
	idxBytes, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(indexPath, append(idxBytes, '\n'), 0o640); err != nil {
		return nil, err
	}
	relIndex, _ := filepath.Rel(destDir, indexPath)

	return &DirBackupEntry{
		Storage:   storage.Name,
		Path:      storage.Path,
		Artifact:  relArtifact,
		IndexFile: filepath.ToSlash(relIndex),
		SHA256:    archiveSHA,
		SizeBytes: archiveSize,
		Files:     entries,
	}, nil
}
