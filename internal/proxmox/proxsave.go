package proxmox

import (
	"archive/tar"
	"bytes"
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

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

// ProxSaveOptions configures host configuration backup via embedded or external ProxSave.
type ProxSaveOptions struct {
	Engine          string   `json:"engine,omitempty"` // ""|"auto"|"embedded"|"external"
	BinaryPath      string   `json:"binary_path,omitempty"`
	ConfigPath      string   `json:"config_path,omitempty"`
	IncludeSecrets  bool     `json:"include_secrets,omitempty"`
	CustomPaths     []string `json:"custom_paths,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	AgePublicKey    string   `json:"age_public_key,omitempty"`
	StagingBaseDir  string   `json:"staging_base_dir,omitempty"`
}

// RunProxSave collects Proxmox host configuration using embedded ProxSave (default)
// or an external proxsave binary (--proxsave-bin), writes the archive under
// <destDir>/host/, and returns its manifest metadata.
func RunProxSave(ctx context.Context, env Env, jobID, destDir string, opts ProxSaveOptions) (*HostConfigBackup, error) {
	env = env.withDefaults()
	if jobID == "" {
		jobID = env.Now().Format("20060102-150405")
	}

	baseTmp := opts.StagingBaseDir
	if baseTmp == "" {
		baseTmp = env.TempDir
	}
	stagingDir, err := os.MkdirTemp(baseTmp, "bdr-proxsave-"+sanitizePathSegment(jobID)+"-")
	if err != nil {
		return nil, fmt.Errorf("create proxsave staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	hostDir := filepath.Join(destDir, "host")
	if err := os.MkdirAll(hostDir, 0o750); err != nil {
		return nil, fmt.Errorf("create host backup dir: %w", err)
	}

	useExternal := strings.TrimSpace(opts.BinaryPath) != "" || strings.EqualFold(strings.TrimSpace(opts.Engine), "external")
	if useExternal {
		return runExternalProxSave(ctx, env, jobID, destDir, hostDir, stagingDir, opts)
	}
	return runEmbeddedProxSave(ctx, env, jobID, destDir, hostDir, stagingDir, opts)
}

func runExternalProxSave(ctx context.Context, env Env, jobID, destDir, hostDir, stagingDir string, opts ProxSaveOptions) (*HostConfigBackup, error) {
	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		bin = "proxsave"
	}
	resolved, err := env.Runner.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("locate proxsave binary %q: %w", bin, err)
	}

	var ver string
	if vOut, vErr := runCmdString(ctx, env.Runner, resolved, "--version"); vErr == nil {
		ver = strings.TrimSpace(vOut)
	}

	args := []string{"--non-interactive", "--output", stagingDir}
	if strings.TrimSpace(opts.ConfigPath) != "" {
		args = append(args, "--config", strings.TrimSpace(opts.ConfigPath))
	}

	out, errOut, runErr := env.Runner.Run(ctx, resolved, args...)
	if len(out) > 0 {
		env.Logger.Info("proxsave stdout", "output", strings.TrimSpace(string(out)))
	}
	if len(errOut) > 0 {
		env.Logger.Warn("proxsave stderr", "output", strings.TrimSpace(string(errOut)))
	}
	if runErr != nil {
		return nil, fmt.Errorf("external proxsave failed: %w", runErr)
	}

	artifactPath, err := findProxSaveArtifact(stagingDir)
	if err != nil {
		return nil, err
	}

	sum, size, err := sha256File(artifactPath)
	if err != nil {
		return nil, fmt.Errorf("hash proxsave artifact: %w", err)
	}

	destName := filepath.Base(artifactPath)
	finalPath := filepath.Join(hostDir, destName)
	if err := copyFileAtomic(artifactPath, finalPath); err != nil {
		return nil, fmt.Errorf("move proxsave artifact to destination: %w", err)
	}

	relArtifact, _ := filepath.Rel(destDir, finalPath)
	return &HostConfigBackup{
		Engine:    "proxsave-external",
		Version:   ver,
		Artifact:  filepath.ToSlash(relArtifact),
		SHA256:    sum,
		SizeBytes: size,
		Encrypted: strings.HasSuffix(destName, ".age"),
	}, nil
}

func runEmbeddedProxSave(ctx context.Context, env Env, jobID, destDir, hostDir, stagingDir string, opts ProxSaveOptions) (*HostConfigBackup, error) {
	colOut, err := collectEmbeddedProxSave(ctx, env, stagingDir, opts)
	if err != nil {
		return nil, err
	}

	archiveBytes, filesCount, err := packDirToTarZst(stagingDir)
	if err != nil {
		return nil, fmt.Errorf("pack proxsave archive: %w", err)
	}

	encrypted := false
	ext := ".tar.zst"
	if strings.TrimSpace(opts.AgePublicKey) != "" {
		enc, err := encryptBytesWithAge(archiveBytes, opts.AgePublicKey)
		if err != nil {
			return nil, fmt.Errorf("encrypt proxsave archive: %w", err)
		}
		archiveBytes = enc
		encrypted = true
		ext = ".tar.zst.age"
	}

	hostname := "pve"
	if env.Hostname != nil {
		if h, herr := env.Hostname(); herr == nil && strings.TrimSpace(h) != "" {
			hostname = strings.Split(strings.TrimSpace(h), ".")[0]
		}
	}
	filename := fmt.Sprintf("proxsave-%s-%s%s", sanitizePathSegment(hostname), sanitizePathSegment(jobID), ext)
	finalPath := filepath.Join(hostDir, filename)
	if err := writeFileAtomic(finalPath, archiveBytes, 0o640); err != nil {
		return nil, fmt.Errorf("write host archive: %w", err)
	}

	sumBytes := sha256.Sum256(archiveBytes)
	relArtifact, _ := filepath.Rel(destDir, finalPath)
	return &HostConfigBackup{
		Engine:      "proxsave-embedded",
		Version:     colOut.Version,
		ProxmoxType: colOut.ProxmoxType,
		Artifact:    filepath.ToSlash(relArtifact),
		SHA256:      hex.EncodeToString(sumBytes[:]),
		SizeBytes:   int64(len(archiveBytes)),
		Encrypted:   encrypted,
		FilesCount:  filesCount,
		FilesFailed: int(colOut.FilesFailed),
	}, nil
}

func findProxSaveArtifact(dir string) (string, error) {
	var candidates []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if strings.HasSuffix(lower, ".tar.zst") ||
			strings.HasSuffix(lower, ".tar.xz") ||
			strings.HasSuffix(lower, ".tar.gz") ||
			strings.HasSuffix(lower, ".tar.zst.age") ||
			strings.HasSuffix(lower, ".tar.xz.age") ||
			strings.HasSuffix(lower, ".age") {
			candidates = append(candidates, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no proxsave archive found in %s", dir)
	}
	sort.Strings(candidates)
	return candidates[len(candidates)-1], nil
}

// packDirToTarZst packs regular files and symlinks under rootDir deterministically.
func packDirToTarZst(rootDir string) ([]byte, int, error) {
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, 0, err
	}
	tw := tar.NewWriter(zw)

	var relPaths []string
	err = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == rootDir || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(rootDir, path)
		if rerr != nil {
			return rerr
		}
		relPaths = append(relPaths, rel)
		return nil
	})
	if err != nil {
		_ = tw.Close()
		_ = zw.Close()
		return nil, 0, err
	}
	sort.Strings(relPaths)

	filesCount := 0
	for _, rel := range relPaths {
		fullPath := filepath.Join(rootDir, rel)
		slashRel := filepath.ToSlash(rel)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, 0, lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, rerr := os.Readlink(fullPath)
			if rerr != nil {
				_ = tw.Close()
				_ = zw.Close()
				return nil, 0, rerr
			}
			hdr, herr := tar.FileInfoHeader(info, target)
			if herr != nil {
				_ = tw.Close()
				_ = zw.Close()
				return nil, 0, herr
			}
			hdr.Name = slashRel
			if werr := tw.WriteHeader(hdr); werr != nil {
				_ = tw.Close()
				_ = zw.Close()
				return nil, 0, werr
			}
			filesCount++
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, 0, rerr
		}
		hdr := &tar.Header{
			Name:    slashRel,
			Mode:    int64(info.Mode().Perm()),
			Size:    int64(len(data)),
			ModTime: info.ModTime(),
		}
		if werr := tw.WriteHeader(hdr); werr != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, 0, werr
		}
		if _, werr := tw.Write(data); werr != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, 0, werr
		}
		filesCount++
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

func encryptBytesWithAge(plaintext []byte, keyOrPassphrase string) ([]byte, error) {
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
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decryptBytesWithAge(ciphertext []byte, secretOrPassphrase string) ([]byte, error) {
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
	return io.ReadAll(r)
}

// WriteManifest writes manifest.json atomically via a temp file + rename.
func WriteManifest(path string, m *Manifest) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o640)
}

// ReadManifest loads and decodes manifest.json.
func ReadManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if m.SchemaVersion <= 0 {
		return nil, fmt.Errorf("invalid manifest schema_version %d", m.SchemaVersion)
	}
	return &m, nil
}

// VerifyManifestArtifacts verifies existence and SHA-256 of every artifact in m.
func VerifyManifestArtifacts(baseDir string, m *Manifest) error {
	if m == nil {
		return fmt.Errorf("manifest is nil")
	}
	check := func(rel, expectedSHA string) error {
		if rel == "" {
			return nil
		}
		full := filepath.Join(baseDir, filepath.FromSlash(rel))
		got, _, err := sha256File(full)
		if err != nil {
			return fmt.Errorf("artifact %s: %w", rel, err)
		}
		if expectedSHA != "" && !strings.EqualFold(got, expectedSHA) {
			return fmt.Errorf("artifact %s: sha256 mismatch (got %s, expected %s)", rel, got, expectedSHA)
		}
		return nil
	}
	if m.HostConfig != nil {
		if err := check(m.HostConfig.Artifact, m.HostConfig.SHA256); err != nil {
			return err
		}
	}
	for _, ds := range m.Datasets {
		if err := check(ds.Artifact, ds.SHA256); err != nil {
			return err
		}
	}
	for _, v := range m.Volumes {
		if err := check(v.Artifact, v.SHA256); err != nil {
			return err
		}
	}
	for _, d := range m.Dirs {
		if err := check(d.Artifact, d.SHA256); err != nil {
			return err
		}
	}
	return nil
}

func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func writeFileAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp := path + ".bdr-tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp := dst + ".bdr-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func sanitizePathSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
