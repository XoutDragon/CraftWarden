package server

// Extra options for Java, set by an admin on the Advanced tab.

import (
	"slices"
	"strings"

	"craftwarden/internal/apierr"
)

const maxJVMArgs = 4000

// Options whose value Java also takes from the next word, which would swallow
// what follows.
var joinedJVMArgs = []string{
	"--add-modules", "--add-opens", "--add-exports", "--add-reads", "--patch-module", "--limit-modules",
	"--upgrade-module-path", "--enable-native-access", "--illegal-native-access", "--source",
}

// Options that would replace what runs, undo the memory limit, run another
// program, or read more options from a file.
var refusedJVMArgs = []string{
	"-jar", "-cp", "-classpath", "--class-path", "-m", "--module", "-p", "--module-path",
	"-Xmx", "-XX:MaxHeapSize", "-XX:OnError", "-XX:OnOutOfMemoryError", "-XX:Flags", "-XX:VMOptionsFile",
}

func parseJVMArgs(text string) ([]string, error) {
	if len(text) > maxJVMArgs {
		return nil, apierr.Invalid("the JVM arguments are too long")
	}
	args := strings.Fields(text)
	for _, a := range args {
		if len(a) < 2 || a[0] != '-' || strings.ContainsRune(a, 0) {
			return nil, apierr.Invalid("every JVM argument starts with a dash and has no spaces in it; check " + a)
		}
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains(joinedJVMArgs, a) {
			return nil, apierr.Invalid("join the value to " + a + " with =, as in " + a + "=VALUE")
		}
		memory := strings.HasPrefix(a, "-Xmx") || strings.HasPrefix(a, "-mx") // -mx is its old name
		if memory || slices.Contains(refusedJVMArgs, name) {
			if memory || name == "-XX:MaxHeapSize" {
				return nil, apierr.Invalid("set the memory limit on the General tab, not with " + a)
			}
			return nil, apierr.Invalid("CraftWarden doesn't allow the JVM argument " + name)
		}
	}
	return args, nil
}

// JVMArgs is the extra options Java is started with.
func (s *Server) JVMArgs() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.programLocked().Java() {
		return "", apierr.Conflict("this type of server doesn't use Java")
	}
	return strings.Join(s.cfg.ExtraArgs, " "), nil
}

func (s *Server) SetJVMArgs(text string) error {
	args, err := parseJVMArgs(text)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.programLocked().Java() {
		return apierr.Conflict("this type of server doesn't use Java")
	}
	if err := s.lookLocked().Keeps(); err != nil {
		return err
	}
	old := s.cfg.ExtraArgs
	if slices.Equal(old, args) {
		return nil
	}
	s.cfg.ExtraArgs = args
	if err := s.saveLocked(); err != nil {
		s.cfg.ExtraArgs = old
		return err
	}
	s.needsRestart = s.needsRestart || s.cmd != nil
	s.m.Hub.Notify()
	return nil
}
