package platform

import (
	"os"
	"path/filepath"
	"runtime"
)

// installedJava lists Java binaries in the folders installers usually use.
func installedJava() []string {
	home, _ := os.UserHomeDir()
	var found []string
	for _, pattern := range javaPatterns(runtime.GOOS, home, os.Getenv) {
		matches, _ := filepath.Glob(pattern)
		found = append(found, matches...)
	}
	return found
}

func javaPatterns(goos, home string, env func(string) string) []string {
	var out []string
	switch goos {
	case "windows":
		var roots []string
		if dir := env("ProgramFiles"); dir != "" {
			roots = append(roots, dir)
		}
		if dir := env("LOCALAPPDATA"); dir != "" {
			roots = append(roots, filepath.Join(dir, "Programs"))
		}
		for _, root := range roots {
			for _, vendor := range []string{"Eclipse Adoptium", "Java", "Microsoft", "Zulu", "Amazon Corretto", "BellSoft"} {
				out = append(out, filepath.Join(root, vendor, "*", "bin", "java.exe"))
			}
		}
	case "darwin":
		for _, root := range []string{"/", home} {
			if root != "" {
				out = append(out, filepath.Join(root, "Library", "Java", "JavaVirtualMachines", "*", "Contents", "Home", "bin", "java"))
			}
		}
		for _, brew := range []string{"/opt/homebrew", "/usr/local"} {
			out = append(out, filepath.Join(brew, "opt", "openjdk*", "bin", "java"))
		}
	default:
		out = append(out, "/usr/lib/jvm/*/bin/java")
	}
	return out
}
