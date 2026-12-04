// image-fetch descarga una imagen completa del bucket del destino a un
// directorio local, listo para `image-write`. Pensado para el entorno de
// recuperación del equipo destino (cualquier máquina con credenciales del
// bucket puede hacerlo, no hace falta estar enrolado).
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func cmdImageFetch(args []string) {
	fs := flag.NewFlagSet("image-fetch", flag.ExitOnError)
	endpoint := fs.String("endpoint", "", "S3 endpoint (host:port)")
	bucket := fs.String("bucket", "", "target bucket")
	prefix := fs.String("prefix", "", "image object prefix (optional)")
	region := fs.String("region", "", "S3 region (fsn1, hel1… optional; auto-detected if empty)")
	accessKey := fs.String("access-key", "", "bucket access key")
	secretKey := fs.String("secret-key", "", "bucket secret key")
	noTLS := fs.Bool("no-tls", false, "no TLS (local MinIO)")
	manifestKey := fs.String("manifest", "", "manifest-*.json object key (see the job result)")
	dir := fs.String("dir", "", "download target directory")
	_ = fs.Parse(args)

	if *prefix != "" {
		*prefix = strings.Trim(*prefix, "/") + "/"
	}
	if *endpoint == "" || *bucket == "" || *accessKey == "" || *manifestKey == "" || *dir == "" {
		fmt.Fprintln(os.Stderr, "missing --endpoint, --bucket, --access-key, --manifest or --dir")
		fs.Usage()
		os.Exit(2)
	}
	reg := *region
	if reg == "" {
		reg = contracts.DetectS3Region(*endpoint)
	}
	log := logging.New("info")
	mc, err := minio.New(*endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(*accessKey, *secretKey, ""),
		Secure:       !*noTLS,
		Region:       reg,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		log.Error("invalid endpoint", "error", err.Error())
		os.Exit(1)
	}
	ctx := context.Background()

	if err := os.MkdirAll(*dir, 0o755); err != nil {
		log.Error("directory", "error", err.Error())
		os.Exit(1)
	}
	// Manifiesto.
	mctx, mcancel := context.WithTimeout(ctx, 5*time.Minute)
	obj, err := mc.GetObject(mctx, *bucket, *manifestKey, minio.GetObjectOptions{})
	if err != nil {
		mcancel()
		log.Error("manifest", "error", err.Error())
		os.Exit(1)
	}
	var manifest pkgimg.Manifest
	if err := json.NewDecoder(obj).Decode(&manifest); err != nil {
		_ = obj.Close()
		mcancel()
		log.Error("invalid manifest", "error", err.Error())
		os.Exit(1)
	}
	_ = obj.Close()
	mcancel()
	if err := manifest.VerifyStructure(); err != nil {
		log.Error("manifest integrity check failed", "error", err.Error())
		os.Exit(1)
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(*dir, "manifest.json"), mb, 0o644); err != nil {
		log.Error("manifest", "error", err.Error())
		os.Exit(1)
	}

	total := 0
	for _, s := range manifest.Streams {
		if s.Blob == "" || s.Zero {
			continue
		}
		total++
	}
	log.Info("downloading image", "segmentos", total, "destino", *dir)
	done := 0
	for _, s := range manifest.Streams {
		if s.Blob == "" || s.Zero {
			continue
		}
		local := filepath.Join(*dir, filepath.Base(s.Blob))
		// Reanudación: si el fichero local ya está y su SHA-256 coincide
		// con el del manifiesto, no se descarga de nuevo.
		if data, err := os.ReadFile(local); err == nil && len(data) == int(s.Bytes) {
			sum := sha256.Sum256(data)
			if strings.EqualFold(hex.EncodeToString(sum[:]), s.SHA256) {
				done++
				continue
			}
		}
		sctx, scancel := context.WithTimeout(ctx, 10*time.Minute)
		err := mc.FGetObject(sctx, *bucket, s.Blob, local, minio.GetObjectOptions{})
		scancel()
		if err != nil {
			log.Error("segment", "blob", s.Blob, "error", err.Error())
			os.Exit(1)
		}
		if data, rerr := os.ReadFile(local); rerr != nil || int64(len(data)) != s.Bytes {
			log.Error("downloaded segment has unexpected size", "blob", s.Blob)
			os.Exit(1)
		} else {
			sum := sha256.Sum256(data)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), s.SHA256) {
				log.Error("downloaded segment is corrupt (SHA-256 mismatch)", "blob", s.Blob)
				os.Exit(1)
			}
		}
		done++
		if done%20 == 0 || done == total {
			log.Info("progress", "segment", fmt.Sprintf("%d/%d", done, total))
		}
	}
	fmt.Println("download complete; now: bdr-agent image-write --segments-dir " + *dir + " --target <disk> --yes")
}
