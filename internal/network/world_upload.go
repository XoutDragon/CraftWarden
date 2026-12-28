package network

// Making the worlds of a network: new ones, and ones uploaded from the user's
// computer, which internal/world takes in.

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
)

// UploadChoice says what to make from an uploaded world.
type UploadChoice struct {
	UploadID  string   `json:"uploadId"`
	World     string   `json:"world"` // its path in the upload
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	MemoryMB  int      `json:"memoryMB"`
	EULA      bool     `json:"eula"`
	SkipPacks []string `json:"skipPacks"`
}

// NewWorld is a world to create inside a network. Version is only given for a
// network's first one; later worlds take the network's.
type NewWorld struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Version  string `json:"version"`
	MemoryMB int    `json:"memoryMB"`
	EULA     bool   `json:"eula"`
}

// CreateNetwork makes a network by creating its first world. With one world it
// has no proxy; the second one brings it.
func (m *Networks) CreateNetwork(ctx context.Context, name string, w NewWorld) (server.View, error) {
	name, err := server.CleanName(name)
	if err != nil {
		return server.View{}, err
	}
	if err := m.link.canLink(w.Kind, w.Version); err != nil {
		return server.View{}, err
	}
	if !w.EULA {
		return server.View{}, apierr.Invalid("accept the Minecraft EULA to add a world")
	}
	return m.CreateFor(ctx, server.Config{Name: cmp.Or(strings.TrimSpace(w.Name), name), Kind: w.Kind, Version: w.Version,
		MemoryMB: w.MemoryMB, GroupName: name}, (*server.Server).WriteEULA)
}

// newWorld says whether a world can be made for a network, before anything is,
// and gives its settings.
func (m *Networks) newWorld(network string, w NewWorld, choice joinChoice) (server.Config, error) {
	var none server.Config
	worlds, err := m.checkTarget(network)
	if err != nil {
		return none, err
	}
	version := worlds[0].Config().Version
	name, err := server.CleanName(w.Name)
	if err != nil {
		return none, err
	}
	if err := m.link.canLink(w.Kind, version); err != nil {
		return none, err
	}
	if err := server.CheckMemory(w.MemoryMB); err != nil {
		return none, err
	}
	if !w.EULA {
		return none, apierr.Invalid("accept the Minecraft EULA to add a world")
	}
	for _, id := range m.plugins.InstalledOn(network) {
		if !slices.Contains(choice.Agreed, id) {
			return none, apierr.Conflict("agree that the network's plugins will cover this world too")
		}
	}
	from, err := m.Installer.Platform(w.Kind)
	if err != nil {
		return none, err
	}
	versions, err := from.Versions(m.Ctx)
	if err != nil {
		return none, err
	}
	if !slices.Contains(versions, version) {
		return none, apierr.Conflict(from.Info().Name + " has no Minecraft " + version + "; choose the other type")
	}
	return server.Config{Name: name, Kind: w.Kind, Version: version, MemoryMB: w.MemoryMB}, nil
}

// addNewWorld creates a server and links it into a network.
func (m *Networks) addNewWorld(network string, w NewWorld, choice joinChoice) (server.View, error) {
	cfg, err := m.newWorld(network, w, choice)
	if err != nil {
		return server.View{}, err
	}
	view, err := m.Add(cfg, (*server.Server).WriteEULA)
	if err != nil {
		return server.View{}, err
	}
	return m.linkNewWorld(network, view, choice)
}

func (m *Networks) linkNewWorld(network string, view server.View, choice joinChoice) (server.View, error) {
	if err := m.join(network, view.ID, choice, true); err != nil {
		// The world is safe in a server of its own.
		return view, apierr.Conflict("the server was made, but not linked: " + err.Error())
	}
	return m.Get(view.ID).View(), nil
}

// addUploadedWorld creates a server around an uploaded world and links it into
// a network. Nothing is made unless everything can be.
func (m *Networks) addUploadedWorld(network string, in UploadChoice, choice joinChoice) (server.View, error) {
	var none server.View
	cfg, err := m.newWorld(network, NewWorld{Name: in.Name, Kind: in.Kind, MemoryMB: in.MemoryMB, EULA: in.EULA}, choice)
	if err != nil {
		return none, err
	}
	w, err := m.uploads.Choose(in.UploadID, in.World)
	if err != nil {
		return none, err
	}
	defer w.Release()
	if err := w.Fits(cfg.Version, "the network"); err != nil {
		return none, err
	}
	view, err := m.Add(cfg, func(s *server.Server) error {
		if err := w.PlaceNew(s.FilesDir(), in.Kind, in.SkipPacks); err != nil {
			return err
		}
		return s.WriteEULA()
	})
	if err != nil {
		return none, err
	}
	w.Used()
	return m.linkNewWorld(network, view, choice)
}
