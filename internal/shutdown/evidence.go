package shutdown

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// LiveOrderingFile 是真实套接字证据的产物文件名。
const LiveOrderingFile = "live-ordering.json"

// WriteLiveProof 把真实套接字演练证据写成 JSON（默认 artifacts/drainlab/live-ordering.json）。
func WriteLiveProof(dir string, p *LiveProof) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(filepath.Join(dir, LiveOrderingFile), b, 0o644)
}
