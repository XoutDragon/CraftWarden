package server

import "path/filepath"

// This file is for the tests of the features, which need servers in states that
// are hard to bring about. A test keeps the panel's own code from using it.

// Inside is what a server keeps, to be read and changed behind its back.
type Inside struct {
	Config  *Config
	State   *string
	Message *string
	Stuck   *string
	Players *[]string
	Load    *Load
}

// Inside calls fn with it, while nothing else can use the server.
func (s *Server) Inside(fn func(in Inside)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(Inside{&s.cfg, &s.state, &s.message, &s.stuck, &s.players, &s.load})
}

// Hear is a line from Minecraft.
func (s *Server) Hear(line string) { s.handleLine(line) }

// Place puts a server in the list that was never installed. Nothing is saved.
func (m *Manager) Place(cfg Config) *Server {
	s := m.Beside(filepath.Join(m.ServersDir(), cfg.ID), cfg)
	s.created = cfg.Created
	m.mu.Lock()
	defer m.mu.Unlock()
	m.servers[cfg.ID] = s
	return s
}

// Drop takes a server from the list and leaves its files.
func (m *Manager) Drop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.servers, id)
}
