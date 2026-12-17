package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Profile almacena la conexión y credencial de un entorno BDR.
type Profile struct {
	URL      string `json:"url"`
	Token    string `json:"token,omitempty"`
	TokenID  string `json:"token_id,omitempty"`
	CAFile   string `json:"ca_file,omitempty"`
	Insecure bool   `json:"insecure,omitempty"`
	Email    string `json:"email,omitempty"`
	Role     string `json:"role,omitempty"`
}

// FileConfig es el fichero persistente de perfiles de bdrctl.
type FileConfig struct {
	CurrentProfile string             `json:"current_profile"`
	Profiles       map[string]Profile `json:"profiles"`
}

// DefaultConfigPath devuelve la ruta por defecto del fichero de configuración.
func DefaultConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("BDR_CONFIG")); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "bdr", "config.json")
}

// LoadConfig lee el fichero de configuración (si no existe devuelve uno vacío).
func LoadConfig(path string) (*FileConfig, error) {
	if path == "" {
		path = DefaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &FileConfig{
				CurrentProfile: "default",
				Profiles:       map[string]Profile{},
			}, nil
		}
		return nil, fmt.Errorf("leer configuración (%s): %w", path, err)
	}
	var cfg FileConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("configuración corrupta (%s): %w", path, err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]Profile{}
	}
	if cfg.CurrentProfile == "" {
		cfg.CurrentProfile = "default"
	}
	return &cfg, nil
}

// SaveConfig guarda el fichero de configuración de forma atómica con permisos 0600.
func SaveConfig(path string, cfg *FileConfig) error {
	if path == "" {
		path = DefaultConfigPath()
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]Profile{}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("crear directorio de configuración (%s): %w", dir, err)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("escribir configuración: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("actualizar configuración: %w", err)
	}
	return nil
}

// ResolvedConn contiene la configuración efectiva tras aplicar precedencia:
// flags > variables de entorno > perfil activo.
type ResolvedConn struct {
	ProfileName string
	URL         string
	Token       string
	CAFile      string
	Insecure    bool
}

func resolveConnection(opts GlobalOpts, cfg *FileConfig) ResolvedConn {
	profName := opts.Profile
	if profName == "" {
		profName = strings.TrimSpace(os.Getenv("BDR_PROFILE"))
	}
	if profName == "" && cfg != nil {
		profName = cfg.CurrentProfile
	}
	if profName == "" {
		profName = "default"
	}

	var p Profile
	if cfg != nil {
		p = cfg.Profiles[profName]
	}

	rc := ResolvedConn{
		ProfileName: profName,
		URL:         p.URL,
		Token:       p.Token,
		CAFile:      p.CAFile,
		Insecure:    p.Insecure,
	}

	if v := strings.TrimSpace(os.Getenv("BDR_URL")); v != "" {
		rc.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("BDR_TOKEN")); v != "" {
		rc.Token = v
	}
	if v := strings.TrimSpace(os.Getenv("BDR_CA_FILE")); v != "" {
		rc.CAFile = v
	}
	if v := strings.TrimSpace(os.Getenv("BDR_INSECURE")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			rc.Insecure = b
		}
	}

	if opts.URL != "" {
		rc.URL = opts.URL
	}
	if opts.Token != "" {
		rc.Token = opts.Token
	}
	if opts.CAFile != "" {
		rc.CAFile = opts.CAFile
	}
	if opts.InsecureSet {
		rc.Insecure = opts.Insecure
	}
	return rc
}
