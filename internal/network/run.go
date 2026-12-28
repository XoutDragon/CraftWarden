package network

// Running a network: the proxy's process, which is run like a server, and
// starting and stopping all of it.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

// proxy returns the network's proxy, which is not one of the servers.
func (m *Networks) proxy(network string) *server.Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.proxyOf[network]; p != nil {
		return p
	}
	link := m.link
	p := m.Beside(filepath.Join(m.netDir(network), "proxy"), server.Config{
		ID: "proxy-" + network, Name: link.label(), Kind: server.KindProxy, Installed: true,
		MemoryMB: proxyMemoryMB, JavaMajor: link.javaMajor(), Launch: link.launch(),
	})
	m.proxyOf[network] = p
	return p
}

func (m *Networks) Proxies() (out []*server.Server) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.proxyOf {
		out = append(out, p)
	}
	return out
}

func (m *Networks) proxyUp(network string) bool {
	m.mu.Lock()
	p := m.proxyOf[network]
	m.mu.Unlock()
	if p == nil {
		return false
	}
	up, state := p.Running()
	return up || state == server.StateStarting || p.ComingBack()
}

func (m *Networks) busy(network string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[network] != nil
}

// StopProxies ends every network's job and proxy, as the panel shuts down.
func (m *Networks) StopProxies(deadline time.Time) {
	m.mu.Lock()
	var jobs []*netJob
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()
	for _, j := range jobs {
		j.stop()
	}
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-time.After(time.Until(deadline)):
		}
	}
	for _, p := range m.Proxies() {
		p.StopAndWait(deadline)
	}
}

func (j *netJob) stop() {
	select {
	case <-j.cancel:
	default:
		close(j.cancel)
	}
}

var errJobStopped = errors.New("stopped")

// startNetJob runs work as the network's one job.
func (m *Networks) startNetJob(network, kind string, work func(j *netJob, step func(string)) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs[network] != nil {
		return apierr.Conflict("the network is busy; try again in a moment")
	}
	if m.Ctx.Err() != nil {
		return apierr.Conflict("CraftWarden is stopping")
	}
	j := &netJob{kind: kind, cancel: make(chan struct{}), done: make(chan struct{})}
	m.jobs[network] = j
	delete(m.messages, network)
	go func() {
		defer close(j.done)
		err := work(j, func(step string) {
			m.mu.Lock()
			j.step = step
			m.mu.Unlock()
			m.Hub.Notify()
		})
		m.mu.Lock()
		delete(m.jobs, network)
		if err != nil && !errors.Is(err, errJobStopped) {
			m.messages[network] = strings.ReplaceAll(err.Error(), m.DataDir, "data")
		}
		m.mu.Unlock()
		m.Hub.Notify()
	}()
	return nil
}

// sameVersion refuses a network whose worlds have drifted apart: the proxy does
// not translate between versions.
func sameVersion(worlds []*server.Server) error {
	for _, s := range worlds[1:] {
		a, b := worlds[0].Config(), s.Config()
		if a.Version != b.Version {
			return apierr.Conflict(fmt.Sprintf("%s has Minecraft %s and %s has %s; all worlds need the same version", a.Name, a.Version, b.Name, b.Version))
		}
	}
	return nil
}

// StartNetwork starts every world, then, once the starting world runs, the
// proxy.
func (m *Networks) StartNetwork(network string, may ...func() error) error {
	worlds := m.members(network)
	if len(worlds) < 2 {
		return apierr.Conflict("this network has one world; start the server itself")
	}
	if m.proxyUp(network) {
		return apierr.Conflict("the network is already running")
	}
	if err := sameVersion(worlds); err != nil {
		return err
	}
	return m.startNetJob(network, "start", func(j *netJob, step func(string)) error {
		return m.bringUp(network, j, step, may...)
	})
}

func (m *Networks) bringUp(network string, j *netJob, step func(string), may ...func() error) error {
	worlds := m.members(network)
	if len(worlds) < 2 {
		return errors.New("the network has one world now")
	}
	step("Starting the worlds")
	for i, s := range worlds {
		if up, _ := s.Running(); up {
			continue
		}
		if err := s.Start(may...); err != nil {
			err = fmt.Errorf("%s did not start: %w", s.Config().Name, err)
			if i == 0 {
				return err
			}
			s.AddLine("[CraftWarden] " + err.Error())
		}
	}
	first := worlds[0]
	step("Waiting for " + first.Config().Name)
	for deadline := time.Now().Add(m.updates.TrialTimeout); ; {
		_, state := first.Running()
		if state == server.StateRunning {
			break
		}
		if state != server.StateStarting {
			return fmt.Errorf("%s stopped while starting; its console says why", first.Config().Name)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s took too long to start", first.Config().Name)
		}
		select {
		case <-j.cancel:
			return errJobStopped
		case <-m.Ctx.Done():
			return errJobStopped
		case <-time.After(100 * time.Millisecond):
		}
	}
	return m.startProxy(network, step)
}

// recordProxy notes which proxy was downloaded. The file is read again, so
// what was changed during the download is kept.
func (m *Networks) recordProxy(network string, r *proxyRelease) error {
	m.change.Lock()
	defer m.change.Unlock()
	f := m.netFile(network)
	if f == nil {
		return errors.New("the network's settings are missing")
	}
	f.Proxy = r
	return m.saveNetFile(network, f)
}

// proxyJar makes sure the proxy is downloaded and is the file recorded.
func (m *Networks) proxyJar(ctx context.Context, network string, step func(string)) (string, error) {
	f := m.netFile(network)
	if f == nil {
		return "", errors.New("the network's settings are missing")
	}
	p := m.proxy(network)
	jar := filepath.Join(p.FilesDir(), "velocity.jar")
	if f.Proxy != nil {
		if sum, err := sha256Of(jar); err == nil && strings.EqualFold(sum, f.Proxy.SHA256) {
			return jar, nil
		}
	}
	step("Downloading " + m.link.label())
	release, err := m.link.latest(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(p.FilesDir(), 0o700); err != nil {
		return "", err
	}
	if err := m.link.download(ctx, release, jar, func(int) {}); err != nil {
		return "", err
	}
	release.URL = ""
	return jar, m.recordProxy(network, &release)
}

// plan is what the proxy is told, from the worlds as they are linked now.
func (m *Networks) plan(network string) (proxyPlan, error) {
	f := m.netFile(network)
	if f == nil {
		return proxyPlan{}, errors.New("the network's settings are missing")
	}
	secret, err := m.secret(network)
	if err != nil {
		return proxyPlan{}, err
	}
	worlds := m.members(network)
	p := proxyPlan{motd: cmp.Or(f.MOTD, f.Name), icon: m.listPicture(network, worlds), ip: f.IP, port: f.Port, secret: secret}
	for _, s := range worlds {
		cfg, meta := s.Config(), f.Worlds[s.ID()]
		if cfg.Link == nil || meta == nil {
			continue
		}
		p.worlds = append(p.worlds, proxyWorld{short: meta.Short, port: cfg.Link.Port})
	}
	return p, nil
}

func (m *Networks) startProxy(network string, step func(string)) error {
	if _, err := m.proxyJar(m.Ctx, network, step); err != nil {
		return err
	}
	plan, err := m.plan(network)
	if err != nil {
		return err
	}
	p := m.proxy(network)
	if err := m.link.configure(p.FilesDir(), plan); err != nil {
		return err
	}
	// What the code that runs servers looks for.
	err = system.WriteFileAtomic(p.PropsPath(), []byte("server-port="+strconv.Itoa(plan.port)+"\n"))
	if err == nil {
		err = system.WriteFileAtomic(filepath.Join(p.FilesDir(), "eula.txt"), []byte("eula=true\n"))
	}
	if err != nil {
		return err
	}
	p.Redact(plan.secret)
	step("Starting " + m.link.label())
	return p.Start()
}

// StopNetwork stops the proxy, then every world.
func (m *Networks) StopNetwork(network string) error {
	if len(m.members(network)) < 2 {
		return apierr.Conflict("this network has one world; stop the server itself")
	}
	m.mu.Lock()
	running := m.jobs[network]
	m.mu.Unlock()
	if running != nil {
		if running.kind != "start" {
			return apierr.Conflict("the network is busy; try again in a moment")
		}
		running.stop()
		<-running.done
	}
	return m.startNetJob(network, "stop", func(_ *netJob, step func(string)) error {
		m.takeDown(network, step)
		return nil
	})
}

// RestartNetwork stops the proxy and every world, then starts them again.
func (m *Networks) RestartNetwork(network string, may ...func() error) error {
	worlds := m.members(network)
	if len(worlds) < 2 {
		return apierr.Conflict("this network has one world; restart the server itself")
	}
	if !m.proxyUp(network) {
		return apierr.Conflict("the network is not running")
	}
	if err := sameVersion(worlds); err != nil {
		return err
	}
	return m.startNetJob(network, "restart", func(j *netJob, step func(string)) error {
		m.takeDown(network, step)
		return m.restart(network, j, step, may...)
	})
}

func (m *Networks) takeDown(network string, step func(string)) {
	step("Stopping " + m.link.label())
	m.proxy(network).StopAndWait(time.Now().Add(m.StopTimeout))
	step("Stopping the worlds")
	worlds := m.members(network)
	for _, s := range worlds {
		_ = s.Stop(false)
	}
	deadline := time.Now().Add(m.StopTimeout)
	for _, s := range worlds {
		for up, _ := s.Running(); up && time.Now().Before(deadline); up, _ = s.Running() {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// UpdateProxy gets the newest proxy, and goes back to the one it had if the new
// one does not start.
func (m *Networks) UpdateProxy(network string) error {
	if len(m.members(network)) < 2 {
		return apierr.Conflict("this network has one world, so it has no proxy")
	}
	return m.startNetJob(network, "proxy", func(j *netJob, step func(string)) error {
		return m.updateProxy(network, j, step)
	})
}

func (m *Networks) updateProxy(network string, j *netJob, step func(string)) error {
	link := m.link
	release, err := link.latest(m.Ctx)
	if err != nil {
		return err
	}
	f := m.netFile(network)
	if f == nil {
		return errors.New("the network's settings are missing")
	}
	if f.Proxy != nil && strings.EqualFold(f.Proxy.SHA256, release.SHA256) {
		return nil
	}
	p := m.proxy(network)
	if err := os.MkdirAll(p.FilesDir(), 0o700); err != nil {
		return err
	}
	jar := filepath.Join(p.FilesDir(), "velocity.jar")
	next, old := jar+".new", jar+".old"
	step("Downloading " + link.label() + " " + release.Version)
	if err := link.download(m.Ctx, release, next, func(int) {}); err != nil {
		return err
	}
	defer os.Remove(next)
	wasUp := m.proxyUp(network)
	p.StopAndWait(time.Now().Add(m.StopTimeout))
	had := f.Proxy
	if had != nil {
		if err := os.Rename(jar, old); err != nil {
			return err
		}
	}
	if err := os.Rename(next, jar); err != nil {
		return err
	}
	release.URL = ""
	if err := m.recordProxy(network, &release); err != nil {
		return err
	}
	if !wasUp {
		return nil // the old file stays beside it
	}
	err = m.startProxy(network, step)
	for deadline := time.Now().Add(90 * time.Second); err == nil; time.Sleep(100 * time.Millisecond) {
		_, state := p.Running()
		if state == server.StateRunning {
			return nil
		}
		if state != server.StateStarting || time.Now().After(deadline) {
			err = errors.New("it did not start")
		}
	}
	if had == nil {
		return fmt.Errorf("the new %s failed: %w", link.label(), err)
	}
	p.StopAndWait(time.Now().Add(m.StopTimeout))
	if back := os.Rename(old, jar); back != nil {
		return errors.Join(err, back)
	}
	if saved := m.recordProxy(network, had); saved != nil {
		return errors.Join(err, saved)
	}
	if again := m.startProxy(network, step); again != nil {
		return errors.Join(err, again)
	}
	return fmt.Errorf("%s %s did not start, so %s is back", link.label(), release.Version, had.Version)
}
