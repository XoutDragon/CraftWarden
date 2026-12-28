package platform

// What differs between kinds of server once they are installed: how they are
// started, what they say on their console, and how their settings are kept.

import (
	"net"
	"os/exec"
	"regexp"
	"strconv"

	"craftwarden/internal/apierr"
)

// ConsoleWords are the lines a kind of server prints that the panel follows.
type ConsoleWords struct {
	Ready, Joined, Left *regexp.Regexp // Joined and Left capture the name
	// Stopping is printed when the server begins to shut down, including for a
	// stop typed in the game, which the panel otherwise hears of only once the
	// process exits.
	Stopping *regexp.Regexp
	// Failed, if there is one, is printed when an error ends the server, which
	// may then exit as if all were well.
	Failed *regexp.Regexp
}

// The start of what the server tells the players, such as who joined. 26.4 puts
// "System chat:" before it. Chat begins with "<", "[" or "*", so what a player
// types can't pass for this.
const ToPlayers = LineStart + `(?:System chat: )?`

// What comes before a message on the server thread. NeoForge and Forge also
// name the part of the game that logged it, as in "[minecraft/MinecraftServer]".
const LineStart = `^(?:\[\d\d:\d\d:\d\d(?:\] \[Server thread/| )INFO\](?: \[[^\]\s]+/[^\]\s]*\])?:|\d{4}-\d\d-\d\d \d\d:\d\d:\d\d \[INFO\]) `

// What comes before a message in Java Edition's console. NeoForge and Forge
// also name the part of the game that logged it, as in
// "[minecraft/DedicatedServer]".
const logPrefix = `INFO\](?: \[[^\]\s]+/[^\]\s]*\])?:? `

var javaConsole = ConsoleWords{
	Ready:    regexp.MustCompile(logPrefix + `Done \([\d.,]+ ?[nm]?s\)!`),
	Joined:   regexp.MustCompile(ToPlayers + `(\.?\w{1,16})(?: \(formerly known as \.?\w+\))? joined the game$`),
	Left:     regexp.MustCompile(ToPlayers + `(\.?\w{1,16}) left the game$`),
	Stopping: regexp.MustCompile(ToPlayers + `Stopping (?:the )?server$`),
	Failed: regexp.MustCompile(`^\[\d\d:\d\d:\d\d(?:\] \[Server thread/| )(?:ERROR|FATAL)\](?: \[[^\]\s]+/[^\]\s]*\])?: ` +
		`Encountered an unexpected exception`),
}

// Program is how one kind of server runs.
type Program interface {
	// Java tells whether the server needs Java and takes a memory limit.
	Java() bool
	Protocol() string // "tcp" or "udp": what players connect over
	DefaultPort() int
	Console() ConsoleWords
	StopCommand() string
	Command(start Start) (*exec.Cmd, error)
	// PortFree fails if something else already has the server's port.
	PortFree(props []Property, port int) error
	ReadSettings(path string) ([]Property, error)
	// ChangeSettings sets the given keys and leaves the others alone.
	ChangeSettings(path string, changes []Property) error
}

// Start is what a program is started with.
type Start struct {
	Dir string // the server's files
	// Java finds the Java the server needs, and Args are what it is given.
	Java func() (string, error)
	Args []string
	// Bedrock finds the Bedrock program among the server's files.
	Bedrock func(dir string) (string, error)
}

// Program returns how a kind runs. Every Java Edition kind runs the same way.
func (in *Installer) Program(kind string) Program {
	if own, ok := in.Programs[kind]; ok {
		return own
	}
	if p, err := in.Platform(kind); err == nil {
		if own, ok := p.(Program); ok {
			return own
		}
	}
	return JavaEdition{}
}

type JavaEdition struct{}

func (JavaEdition) Java() bool            { return true }
func (JavaEdition) Protocol() string      { return "tcp" }
func (JavaEdition) DefaultPort() int      { return 25565 }
func (JavaEdition) Console() ConsoleWords { return javaConsole }
func (JavaEdition) StopCommand() string   { return "stop" }

func (JavaEdition) Command(start Start) (*exec.Cmd, error) {
	java, err := start.Java()
	if err != nil {
		return nil, err
	}
	return exec.Command(java, start.Args...), nil
}

func (JavaEdition) PortFree(_ []Property, port int) error {
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return portTaken(port)
	}
	return ln.Close()
}

func portTaken(port int) error {
	return apierr.Conflict("port " + strconv.Itoa(port) + " is already in use; stop the other program or change the port on the General tab")
}

func (JavaEdition) ReadSettings(path string) ([]Property, error) { return ReadProperties(path) }

func (JavaEdition) ChangeSettings(path string, changes []Property) error {
	props, err := ReadProperties(path)
	if err != nil {
		return err
	}
	for _, c := range changes {
		props = SetProp(props, c.Key, c.Value)
	}
	return WriteProperties(path, props)
}
