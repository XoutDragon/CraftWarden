package optimize

import (
	"fmt"
	"math"
	"slices"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// facts are what advice is made from.
type facts struct {
	kind, version string
	takes         string // "mods", "plugins" or ""
	addons        int
	lithium       bool
	players       int // to give advice for

	limitMB    int
	computerMB int // 0 if unknown
	othersMB   int // what the other running servers may use

	view, simulation int // 0 if the server has no such setting
	load             server.Load
	running          bool
	needsRestart     bool
	tickMS           float64 // 0 if unknown
}

// Advice is what a check found.
type Advice struct {
	Players     int          `json:"players"` // what the advice is for
	Memory      string       `json:"memory"`
	Speed       string       `json:"speed"`
	Suggestions []Suggestion `json:"suggestions"`
	Numbers     Numbers      `json:"numbers"`
}

// Suggestion is one thing to do. At most one of Memory, Setting and Open is
// there; without any, it is for the person to do elsewhere.
type Suggestion struct {
	Title    string             `json:"title"`
	Why      string             `json:"why"`
	MemoryMB int                `json:"memoryMB,omitempty"` // the limit to set
	Setting  *platform.Property `json:"setting,omitempty"`  // the line of server.properties to set
	Open     string             `json:"open,omitempty"`     // the page of the server to do it on
}

// Numbers are what the advice rests on.
type Numbers struct {
	LimitMB       int     `json:"limitMB"`
	NeededMB      int     `json:"neededMB"` // an estimate
	ComputerMB    int     `json:"computerMB"`
	Addons        int     `json:"addons"`
	MostPlayers   int     `json:"mostPlayers"`
	PlayedMinutes int     `json:"playedMinutes"`
	FellBehind    int     `json:"fellBehind"`
	TickMS        float64 `json:"tickMS"` // 0 if not measured; above 50 is lag
	View          int     `json:"viewDistance"`
	Simulation    int     `json:"simulationDistance"`
}

const (
	// Minecraft aims at 20 steps a second.
	fullTick = 50.0
	// From here on there is no room for a busier moment.
	slowTick = 45.0
	// What a verdict on the speed takes, and one on lag that is there right now.
	// The first minutes go to loading the world around new arrivals.
	enoughPlay = 10 * time.Minute
	somePlay   = 2 * time.Minute
	// Left for the system, CraftWarden and what Java uses besides its limit.
	reserveMB = 1536
	// Going below these is noticed more than the lag.
	leastView, leastSimulation = 6, 4
)

// sizes are the memory limits offered, as in the panel's own list.
var sizes = []int{1024, 2048, 3072, 4096, 6144, 8192, 12288, 16384, 24576, 32768, 49152, 65536}

// neededMB estimates a memory limit: 4 GB suits ten players without mods, and
// 8 GB suits them with 150.
func neededMB(takes string, addons, players int) int {
	gb := 2.5 + float64(players)/10
	if more := float64(max(0, addons-20)); takes == platform.ContentMods {
		gb += min(more*0.033, 7)
	} else {
		gb += min(more*0.05, 2) // plugins
	}
	return int(math.Ceil(gb * 1024))
}

func advise(f facts) Advice {
	need := neededMB(f.takes, f.addons, f.players)
	a := Advice{Players: f.players, Suggestions: []Suggestion{}, Numbers: Numbers{
		LimitMB: f.limitMB, NeededMB: need, ComputerMB: f.computerMB, Addons: f.addons,
		MostPlayers: f.load.MostPlayers, PlayedMinutes: int(f.load.Played.Minutes()), FellBehind: f.load.FellBehind,
		TickMS: f.tickMS, View: f.view, Simulation: f.simulation,
	}}
	a.memory(f, need)
	a.speed(f)
	return a
}

func (a *Advice) suggest(s Suggestion) { a.Suggestions = append(a.Suggestions, s) }

func (a *Advice) memory(f facts, need int) {
	who := count(f.players, "player")
	if f.takes != platform.ContentNone && f.addons > 0 {
		who = count(f.addons, f.takes[:len(f.takes)-1]) + " and " + who
	}
	a.Memory = fmt.Sprintf("%s is enough for %s.", gb(f.limitMB), who)

	room := math.MaxInt
	if f.computerMB > 0 {
		room = f.computerMB - f.othersMB - reserveMB
	}
	ranOut := f.load.OutOfMemoryMB >= f.limitMB && f.load.OutOfMemoryMB > 0
	want := atLeast(need)
	if ranOut {
		want = max(want, atLeast(f.limitMB+1))
	}
	switch {
	case f.limitMB < need || ranOut:
		why := fmt.Sprintf("It has %s. For %s, %s is a better fit.", gb(f.limitMB), who, gb(want))
		if ranOut {
			why = fmt.Sprintf("Java ran out of memory with %s.", gb(f.limitMB))
		}
		a.Memory = fmt.Sprintf("%s is tight for %s.", gb(f.limitMB), who)
		if ranOut {
			a.Memory = fmt.Sprintf("%s was not enough.", gb(f.limitMB))
		}
		fits := atMost(room)
		switch {
		case want <= room:
			a.suggest(Suggestion{Title: "Raise the memory limit to " + gb(want), Why: why + " This computer has room for it.", MemoryMB: want})
		case fits > f.limitMB:
			a.suggest(Suggestion{Title: "Raise the memory limit to " + gb(fits), MemoryMB: fits,
				Why: why + " " + gb(fits) + " is what this computer has room for" + besides(f) + "."})
		default:
			title := "Plan for fewer players, or a computer with more memory"
			if f.addons > 20 {
				title = "Use fewer " + f.takes + ", or a computer with more memory"
			}
			if f.othersMB > 0 {
				title = "Stop another server to make room"
			}
			a.suggest(Suggestion{Title: title, Why: why + " This computer has no room for more" + besides(f) + "."})
		}
	case f.limitMB > room:
		why := "This computer has too little memory for this limit" + besides(f) + ". If it fills up, everything on it slows down or the server is ended."
		if fits := atMost(room); fits >= need {
			a.suggest(Suggestion{Title: "Lower the memory limit to " + gb(fits), MemoryMB: fits,
				Why: why + fmt.Sprintf(" %s is still enough for %s.", gb(fits), who)})
		} else if f.othersMB > 0 {
			a.suggest(Suggestion{Title: "Don't run all these servers at once", Why: why})
		} else {
			a.suggest(Suggestion{Title: "Use a computer with more memory", Why: why})
		}
	}
}

func (a *Advice) speed(f facts) {
	now := ""
	if f.tickMS > 0 {
		now = fmt.Sprintf(" Right now one step of the game takes %.0f ms, and it has to fit in %.0f.", f.tickMS, fullTick)
	}
	often := f.load.FellBehind >= max(3, int(f.load.Played.Hours()))
	slowNow := f.tickMS >= slowTick
	switch {
	case f.needsRestart:
		a.Speed = "Some changes wait for a restart. Restart the server, and check again once people have played."
		return
	case f.load.Played >= somePlay && slowNow, f.load.Played >= enoughPlay && often:
	case f.load.Played < enoughPlay:
		a.Speed = fmt.Sprintf("Too early to say whether this computer is fast enough. That takes %d minutes with someone online, and so far there were %d since the last start or change.",
			int(enoughPlay.Minutes()), int(f.load.Played.Minutes())) + now
		if slowNow {
			a.Speed += " That is slow, but normal in the first minutes."
		}
		return
	default:
		a.Speed = "This computer keeps up with the server." + now
		return
	}

	a.Speed = "This computer can't keep up with the server, which players notice as lag." + now
	if f.load.FellBehind > 0 {
		a.Speed += fmt.Sprintf(" It fell behind %s in %s of play.", times(f.load.FellBehind), span(f.load.Played))
	}
	before := len(a.Suggestions)
	if to := lower(f.simulation, 6, leastSimulation); to > 0 {
		a.setting("simulation-distance", "simulation distance", to,
			"This helps most. Animals, crops and machines farther than this from every player stand still.")
	}
	if to := lower(f.view, 8, leastView); to > 0 {
		a.setting("view-distance", "view distance", to, "Players see less far, and the server has fewer chunks to load and send.")
	}
	if hasLithium(f) && !f.lithium {
		a.suggest(Suggestion{Title: "Add the mod Lithium", Open: "content",
			Why: "It makes the server's work lighter without changing how the game plays. Players don't need it."})
	}
	if len(a.Suggestions) > before {
		return
	}
	// Nothing easy is left, so it is the processor.
	if f.kind == platform.KindVanilla {
		a.suggest(Suggestion{Title: "Move the world to a Paper server",
			Why: "Paper runs the same world faster. Create one with the same Minecraft version, and import this world there."})
	}
	less := "fewer animals and machines in the world"
	if f.addons > 0 {
		less = "fewer " + f.takes + ", " + less
	}
	a.suggest(Suggestion{Title: "Give it less to do, or a faster processor",
		Why: "The distances are low already. What is left is " + less + ", or a faster processor. Minecraft does most of its work on one core, so a faster core helps and more cores hardly do."})
}

func (a *Advice) setting(key, name string, to int, why string) {
	a.suggest(Suggestion{Title: fmt.Sprintf("Lower the %s to %d", name, to), Why: why,
		Setting: &platform.Property{Key: key, Value: fmt.Sprint(to)}})
}

// lower is the next step down for a distance, or 0 if it is low already.
func lower(now, first, least int) int {
	switch {
	case now > first:
		return first
	case now > least:
		return least
	}
	return 0
}

// hasLithium says whether Lithium is made for this type and version.
func hasLithium(f facts) bool {
	return f.kind == platform.KindFabric || f.kind == platform.KindNeoForge && platform.CompareVersions(f.version, "1.21.1") >= 0
}

// atLeast is the smallest size that holds mb.
func atLeast(mb int) int {
	if i := slices.IndexFunc(sizes, func(size int) bool { return size >= mb }); i >= 0 {
		return sizes[i]
	}
	return max(mb, sizes[len(sizes)-1])
}

// atMost is the largest size within mb, or 0.
func atMost(mb int) int {
	fits := 0
	for _, size := range sizes {
		if size <= mb {
			fits = size
		}
	}
	return fits
}

func besides(f facts) string {
	if f.othersMB > 0 {
		return " beside the other servers that are running"
	}
	return ""
}

func gb(mb int) string {
	return fmt.Sprintf("%g GB", math.Round(float64(mb)/1024*10)/10)
}

func count(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func span(d time.Duration) string {
	if d < 2*time.Hour {
		return count(int(d.Minutes()), "minute")
	}
	return count(int(d.Hours()), "hour")
}
