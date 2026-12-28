package fakes

import (
	"bufio"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// minecraft talks as a Java server does.
func minecraft() {
	say := func(s string) { fmt.Println("[12:00:00] [Server thread/INFO]: " + s) }
	// For updates: a version 2 mod converts the world as a newer Minecraft
	// would, and two of them then fail to start.
	if found, _ := filepath.Glob("mods/*-2.jar"); len(found) > 0 {
		_ = os.WriteFile("world/level.dat", []byte("converted"), 0o600)
	}
	if _, err := os.Stat("mods/crash-2.jar"); err == nil {
		say("Failed to load crash-2.jar")
		os.Exit(1)
	}
	// Before it says that it is done, as Minecraft does.
	if os.Getenv("FAKE_LOCK") == "1" {
		defer lockWorld()()
	}
	if port := os.Getenv("FAKE_MANAGEMENT_PORT"); port != "" {
		say("Json-RPC Management connection listening on localhost:" + port)
	}
	if _, err := os.Stat("mods/hang-2.jar"); err != nil {
		say(`Done (1.234s)! For help, type "help"`)
	}
	mode := os.Getenv("FAKE_SAVE")
	saving, slow := true, false
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch cmd := in.Text(); cmd {
		case "slowstop":
			slow = true
		case "stop":
			if slow {
				time.Sleep(time.Second)
			}
			say("Stopping the server")
			return
		case "end": // Velocity's word for stop
			if _, err := os.Stat("velocity.jar"); err == nil {
				say("Shutting down the proxy...")
				return
			}
			say(cmd)
		case "crash":
			os.Exit(1)
		case "save-off":
			if mode == "stale" { // an earlier save-all finishes only now
				say("Saved the game")
			}
			if saving {
				say("Automatic saving is now disabled")
			} else {
				say("Saving is already turned off")
			}
			saving = false
		case "save-on":
			if saving {
				say("Saving is already turned on")
			} else {
				say("Automatic saving is now enabled")
			}
			saving = true
		case "op save-on":
			saving = true
			say("[Steve: Automatic saving is now enabled]")
		case "op save-all":
			say("[Steve: Saving the game (this may take a moment!)]")
			say("[Steve: Saved the game]")
		case "quiet save-on": // with logAdminCommands off
			saving = true
		case "save-all flush":
			switch mode {
			case "silent", "stale": // never finishes saving
			case "chat": // a player saying the words is not the server saying them
				say("<Steve> Saved the game")
				say("<Steve> [12:00:00] [Server thread/INFO]: Saved the game")
			case "stops":
				say("Stopping the server")
				say("Saved the game")
			default:
				say("System chat: Saving the game (this may take a moment!)")
				say("System chat: Saved the game") // as 26.4 words it
			}
		case "tick query": // as 26.4 answers
			if took := cmp.Or(os.Getenv("FAKE_TICK"), "0.8"); took != "silent" {
				say("System chat: The game is running normally")
				say("System chat: Target tick rate: 20.0 per second.\nAverage time per tick: " + took + "ms (Target: 50.0ms)")
				say("System chat: Percentiles: P50: 0.5ms P95: 2.5ms P99: 5.1ms. Sample: 100")
			}
		case "hang":
			time.Sleep(time.Minute)
		default:
			if about, ok := strings.CutPrefix(strings.TrimPrefix(cmd, "minecraft:"), "help"); ok {
				javaHelp(strings.TrimSpace(about), func(s string) { say("System chat: " + s) })
				continue
			}
			say(cmd)
		}
	}
}

// javaHelp answers as Minecraft 26.4.1 does, with a few of its commands.
func javaHelp(about string, say func(string)) {
	answers := map[string][]string{
		"": {"/advancement (grant|revoke)", "/execute (run|as|positioned)", "/gamemode <gamemode> [<target>]", "/gamerule (pvp|minecraft:pvp|random_tick_speed)",
			"/give <targets> <item> [<count>]", "/minecraft:give <targets> <item> [<count>]", "/kick <targets> [<reason>]", "/say <message>",
			"/setblock <pos> <block> [destroy|keep]", "/stop", "/teleport (<location>|<destination>|<targets>)", "/tp -> teleport", "/eco [<args>]"},
		"advancement":         {"/advancement grant <targets> (only|everything)", "/advancement revoke <targets> (only|everything)"},
		"advancement grant 1": {"/advancement grant 1 only <advancement> [<criterion>]", "/advancement grant 1 everything"},
		"execute":             {"/execute run ...", "/execute as <targets> -> execute", "/execute positioned (<pos>|as)"},
		"execute positioned":  {"/execute positioned <pos> -> execute", "/execute positioned as <targets> -> execute"},
		"gamerule":            {"/gamerule pvp [<value>]", "/gamerule minecraft:pvp [<value>]", "/gamerule random_tick_speed [<value>]"},
		"teleport":            {"/teleport <location>", "/teleport <destination>", "/teleport <targets> (<location>|<destination>)"},
	}
	lines, ok := answers[about]
	if !ok {
		lines = []string{"Unknown command or insufficient permissions"}
	}
	for _, line := range lines {
		say(line)
	}
}

// bedrock talks as Mojang's Bedrock server 1.26.71.1 does.
func bedrock() {
	line := func(level, s string) { fmt.Println("[2026-12-25 20:48:38:458 " + level + "] " + s) }
	say := func(s string) { line("INFO", s) }
	say("Server started.")
	mode := os.Getenv("FAKE_SAVE")
	held, queries := false, 0
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch cmd := in.Text(); cmd {
		case "stop":
			say("Server stop requested.")
			say("Stopping server...")
			fmt.Println("Quit correctly")
			return
		case "crash":
			os.Exit(1)
		case "save hold":
			if held {
				line("ERROR", "The command is already running")
				continue
			}
			held, queries = true, 0
			say("Saving...")
		case "save query":
			if queries++; !held || queries < 2 || mode == "never" {
				line("ERROR", "A previous save has not been completed.")
				continue
			}
			say("Data saved. Files are now ready to be copied.")
			list := os.Getenv("FAKE_LIST")
			if list == "" {
				list = "Bedrock level/db/000001.ldb:5, Bedrock level/db/CURRENT:4, Bedrock level/level.dat:3"
			}
			fmt.Println(list)
			if mode == "resumed" { // someone lets go behind our back
				held = false
			}
		case "save resume":
			if !held {
				line("ERROR", "A previous save has not been completed.")
				continue
			}
			held = false
			say("Changes to the world are resumed.")
		case "help", "help 1":
			say("§2--- Showing help page 1 of 2 (/help <page>) ---\n/deop <player: target>\n/gamerule locatorbar [value: Boolean]\n" +
				"§2Tip: Use the <tab> key while typing a command to auto-complete the command or its arguments")
		case "help 2":
			say("§2--- Showing help page 2 of 2 (/help <page>) ---\n/tell <target: target> <message: message>\n" +
				"§2Tip: Use the <tab> key while typing a command to auto-complete the command or its arguments")
		case "help craftwarden":
			line("ERROR", `Syntax error: Unexpected "craftwarden": at "/help >>craftwarden<<"`)
		default:
			say(cmd)
		}
	}
}

// installer is what the test binary does when started as a NeoForge or
// Forge installer. The fake installer jar holds the folder under libraries/
// that the real one would fill. FAKE_INSTALLER makes it misbehave.
func installer(jar string) int {
	lib, err := os.ReadFile(jar)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println("Downloading libraries")
	switch os.Getenv("FAKE_INSTALLER") {
	case "fail":
		for i := range 20 {
			fmt.Println("step", i)
		}
		fmt.Fprint(os.Stderr, "There was an error during installation") // no newline
		return 1
	case "hang":
		time.Sleep(time.Minute)
		return 0
	case "nothing":
		return 0
	}
	dir := filepath.Join("libraries", filepath.FromSlash(string(lib)))
	err = os.MkdirAll(dir, 0o755)
	for _, name := range []string{"unix_args.txt", "win_args.txt"} {
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), []byte("-jar loader.jar"), 0o600)
		}
	}
	if err == nil {
		err = os.WriteFile(jar+".log", []byte("log"), 0o600)
	}
	if err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println("The server installed successfully")
	return 0
}
