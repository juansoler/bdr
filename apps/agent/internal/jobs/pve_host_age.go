package jobs

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

const ageArmoredHeader = "-----BEGIN AGE ENCRYPTED FILE-----"
const ageBinaryHeader = "age-encryption.org/v1"

// isAgeEncrypted reports whether data looks like an age-encrypted payload.
func isAgeEncrypted(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return bytes.HasPrefix(trimmed, []byte(ageBinaryHeader)) || bytes.HasPrefix(trimmed, []byte(ageArmoredHeader))
}

// encryptWithAge encrypts plaintext using either an age X25519 public key
// ("age1...") or a passphrase (scrypt recipient).
func encryptWithAge(plaintext []byte, keyOrPassphrase string) ([]byte, error) {
	k := strings.TrimSpace(keyOrPassphrase)
	if k == "" {
		return nil, fmt.Errorf("age public key or passphrase is empty")
	}

	var recipient age.Recipient
	if strings.HasPrefix(k, "age1") {
		r, err := age.ParseX25519Recipient(k)
		if err != nil {
			return nil, fmt.Errorf("invalid age public key: %w", err)
		}
		recipient = r
	} else {
		r, err := age.NewScryptRecipient(k)
		if err != nil {
			return nil, fmt.Errorf("invalid age passphrase: %w", err)
		}
		recipient = r
	}

	var out bytes.Buffer
	w, err := age.Encrypt(&out, recipient)
	if err != nil {
		return nil, fmt.Errorf("age encrypt init: %w", err)
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, fmt.Errorf("age encrypt write: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("age encrypt close: %w", err)
	}
	return out.Bytes(), nil
}

// decryptWithAge decrypts an age-encrypted payload using either an age
// X25519 secret key ("AGE-SECRET-KEY-...") or a passphrase.
func decryptWithAge(ciphertext []byte, secretOrPassphrase string) ([]byte, error) {
	k := strings.TrimSpace(secretOrPassphrase)
	if k == "" {
		return nil, fmt.Errorf("age secret key or passphrase is required to decrypt")
	}

	var identity age.Identity
	if strings.HasPrefix(k, "AGE-SECRET-KEY-") {
		id, err := age.ParseX25519Identity(k)
		if err != nil {
			return nil, fmt.Errorf("invalid age secret key: %w", err)
		}
		identity = id
	} else {
		id, err := age.NewScryptIdentity(k)
		if err != nil {
			return nil, fmt.Errorf("invalid age passphrase: %w", err)
		}
		identity = id
	}

	r, err := age.Decrypt(bytes.NewReader(ciphertext), identity)
	if err != nil {
		return nil, fmt.Errorf("age decrypt: %w", err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("age read decrypted stream: %w", err)
	}
	return plain, nil
}

// packDirToTarZst packs all regular files and symlinks under rootDir into a
// zstd-compressed tar archive in memory, returning the archive bytes and file count.
func packDirToTarZst(rootDir string) ([]byte, int, error) {
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, 0, fmt.Errorf("zstd writer: %w", err)
	}
	tw := tar.NewWriter(zw)

	filesCount := 0
	err = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == rootDir {
			return nil
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			hdr, err := tar.FileInfoHeader(info, linkTarget)
			if err != nil {
				return err
			}
			hdr.Name = rel
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			filesCount++
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Name:    rel,
			Mode:    int64(info.Mode().Perm()),
			Size:    int64(len(data)),
			ModTime: info.ModTime(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		filesCount++
		return nil
	})
	if err != nil {
		_ = tw.Close()
		_ = zw.Close()
		return nil, 0, err
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return nil, 0, err
	}
	if err := zw.Close(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), filesCount, nil
}

// writeLocalPVEHostCopy writes a local 3-2-1 copy of the host archive and its
// .sha256 sidecar, returning the written file path.
func writeLocalPVEHostCopy(destPath, node, manifestID string, encrypted bool, data []byte) (string, error) {
	target := strings.TrimSpace(destPath)
	if target == "" {
		return "", nil
	}
	ext := ".tar.zst"
	if encrypted {
		ext = ".tar.zst.age"
	}
	isDir := strings.HasSuffix(target, "/") || strings.HasSuffix(target, "\\")
	if !isDir {
		if st, err := os.Stat(target); err == nil && st.IsDir() {
			isDir = true
		}
	}
	if isDir {
		safeNode := strings.ReplaceAll(strings.TrimSpace(node), "/", "_")
		if safeNode == "" {
			safeNode = "pve-host"
		}
		target = filepath.Join(target, fmt.Sprintf("%s-%s%s", safeNode, manifestID, ext))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return "", fmt.Errorf("create local copy dir: %w", err)
	}
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return "", fmt.Errorf("write local copy: %w", err)
	}
	sum := sha256.Sum256(data)
	sumLine := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), filepath.Base(target))
	_ = os.WriteFile(target+".sha256", []byte(sumLine), 0o600)
	return target, nil
}

// normalizeProxSaveArchivePath maps ProxSave's native staging paths
// (etc/pve/..., etc/..., var/lib/proxsave-info/...) onto BDR's layered
// restore paths (pve/..., system/..., dr/...) while leaving legacy BDR
// archive paths unchanged. Paths containing NUL bytes or escaping the
// archive root via ".." are rejected by returning "".
func normalizeProxSaveArchivePath(rel string) string {
	if strings.ContainsRune(rel, 0) {
		return ""
	}
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
	if rel == "" {
		return ""
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return ""
	}
	rel = cleaned
	switch {
	case strings.HasPrefix(rel, "etc/pve/"):
		return "pve/" + strings.TrimPrefix(rel, "etc/pve/")
	case strings.HasPrefix(rel, "etc/"):
		return "system/" + rel
	case strings.HasPrefix(rel, "var/lib/proxsave-info/"):
		return "dr/" + strings.TrimPrefix(rel, "var/lib/proxsave-info/")
	case strings.HasPrefix(rel, "var/"),
		strings.HasPrefix(rel, "root/"),
		strings.HasPrefix(rel, "opt/"):
		return "system/" + rel
	default:
		return rel
	}
}
