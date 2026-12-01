// Package toolpath 让 cmd 下的压测/分析工具无论从哪个目录启动，
// 都把产物写回仓库根的 artifacts/ 下。
package toolpath

import (
	"os"
	"path/filepath"
)

// RepoRoot 从工作目录向上查找含 go.mod 的目录；找不到时回退到 cwd。
func RepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "." // 未找到，保持相对路径行为
		}
		dir = parent
	}
}

// Artifact 返回仓库根下 artifacts/<parts...> 的绝对路径，并创建目录。
func Artifact(parts ...string) (string, error) {
	all := append([]string{RepoRoot(), "artifacts"}, parts...)
	dir := filepath.Join(all[:len(all)-1]...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(append([]string{dir}, all[len(all)-1])...), nil
}
