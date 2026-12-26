// SPDX-License-Identifier: GPL-3.0-only

// Command testserver stands in for java in the tests: it prints what a real
// Minecraft server prints and fails in the same ways. It ignores its arguments,
// works in the current directory and is controlled with environment variables:
//
//	FAKE_MODE         what to do, normal by default; the modes are below
//	FAKE_DELAY        how long slow takes to start, slow-stop to save and crash-later to crash
//	FAKE_ORPHAN_LIFE  how long it lives without its console, 15s by default
//	FAKE_FORMAT       paper to print what Paper prints: no thread in stdout, but still in the log
//	FAKE_GAME         the game version whose world save-all writes, none by default
//	FAKE_UNKNOWN      names, separated by commas, that no account has
//
// Each can also be in a file fake.env in that directory, a KEY=value a line, so that tests
// running at the same time can each have their own. A variable that is set wins.
//
// The modes, which fail before the console is open:
//
//	incompatible-mod  a mod does not load; exit 1
//	eula              the EULA is not accepted; exit 0
//	mod-crash         a mod fails to start; exit 0
//	port-in-use       the port is taken; exit 0
//	crash-early       an error before it is ready; exit 1
//	slow              says it is ready, and takes FAKE_DELAY to be, and longer while there is
//	                  a file hold.start, for 30s at most
//
// The modes of a server that is up:
//
//	crash-later       exit 1 after FAKE_DELAY
//	plugin-not-loaded Paper did not load the plugin Shop as it started
//	oom               killed with SIGKILL, with nothing said
//	flood             prints 100000 lines and goes on
//	flood-until-told  prints until there is a file flood.stop
//	grandchild        leaves a child that keeps stdout open
//	no-save           save-all says nothing
//	silent-admin      whitelist, op, deop, ban, pardon and kick say and do nothing
//	other-list        list answers as a plugin that replaces it, but not minecraft:list on Paper
//	slow-stop         stop and SIGTERM take FAKE_DELAY, and longer in the step of the players or
//	                  of the world while there is a file hold.players or hold.world, for 30s at most
//	crash-on-stop     stop and SIGTERM also print a crash
//	ignore-stop       stop does nothing
//	ignore-all        stop and SIGTERM do nothing
//
// Every mode answers to these console commands: list, with the players in players.txt, and their accounts with uuids,
// and after what waitForLate does (it logs late.txt and waits until the file is gone,
// or exits with code 1 after 30s), log, which logs the rest of the line, say, those about
// the lists of players below, and
// stop, which prints Saving players and Saving worlds before it exits with code 0.
// crash exits with code 1, exit0 with code 0 without a word, and crash-report and
// crash-unsaved fail like the game itself, with code 0. SIGTERM says that it stops,
// writes saved.txt and exits with code 143. half writes the rest of the line to stdout
// without ending it, long does it with as many letters as it says, and crashing
// prints a crash and goes on. stderr writes the rest of the line there. tellraw says nothing
// in the log, like in the game, unless there is nobody to tell: what players read is in
// told.txt, a line each with the time in milliseconds before it. save-off, save-all
// and save-on are there too.
//
// whitelist on, off, add, remove and reload, op, deop, ban NAME [REASON], pardon and
// kick NAME [REASON] work as in the game. It reads whitelist.json, ops.json,
// banned-players.json, usercache.json and white-list, enforce-whitelist and
// op-permission-level of server.properties as it starts, and writes them as they
// change: only whitelist reload reads whitelist.json again. Who is kicked leaves
// players.txt. kick also takes @a, for everybody, and
// @a[name=!"NAME",name=!"NAME"], for everybody but those; in the format of Paper it is
// minecraft:kick too, and list minecraft:list. After each one it does what after-kick.txt says, and only then
// answers: a line join NAME for who comes in, or one of these commands.
//
// It leaves in inherited.txt what its parent should not have passed on: open files and
// variables about handoffs, and in mods-at-start.txt the files in mods as it starts. It
// exits when its stdin is closed, so it never outlives a test that died.
//
// Like the game, it writes to logs/latest.log what it prints, after compressing the
// one of the last time.
//
// If another one is already running in the same directory it exits at once and
// leaves a file there, two-servers.txt.
//
// With --reports --output DIR it is the report generator of the game instead: it
// copies commands.json and registries.json from the folder FAKE_FIXTURES to
// DIR/reports, after extracting some libraries in the current directory like the real
// one. It notes each call in reports-calls.txt, in the folder of the server, which is
// the nearest one above the jar with an mcsctl.json, and reads FAKE_REPORTS from the
// fake.env there: fail makes it fail and hang makes it wait, for a minute at most.
// Each line of reports-calls.txt has its PID, its working directory and its arguments.
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/testutil"
)

const (
	floodLines = 100_000
	// The most that flood-until-told prints if nobody tells it to end.
	floodMost = 5_000_000
)

var (
	output io.Writer = os.Stdout
	// logOut is the log alone, where Paper writes the thread that it leaves out
	// of stdout.
	logOut io.Writer = io.Discard
	paper  bool
)

func main() {
	if slices.Contains(os.Args[1:], "--reports") {
		reports(os.Args[1:])
		return
	}
	inherited := inheritedThings() // before opening anything
	mode := setting("FAKE_MODE")
	if mode == "hold-stdout" { // the child of mode grandchild
		time.Sleep(30 * time.Second)
		return
	}
	var delay time.Duration
	if v := setting("FAKE_DELAY"); v != "" {
		var err error
		if delay, err = time.ParseDuration(v); err != nil {
			fmt.Fprintln(os.Stderr, "testserver:", err)
			os.Exit(2)
		}
	}
	fmt.Fprintln(os.Stderr, "testserver: mode", mode)
	paper = setting("FAKE_FORMAT") == "paper"
	lock := lockDir()
	defer lock.Close() // keeps it reachable: the lock goes with the file

	if err := os.WriteFile("inherited.txt", []byte(inherited), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
	}
	if jars, err := os.ReadDir("mods"); err == nil {
		var names []string
		for _, j := range jars {
			names = append(names, j.Name())
		}
		if err := os.WriteFile("mods-at-start.txt", []byte(strings.Join(names, "\n")), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "testserver:", err)
		}
	}

	signal.Ignore(syscall.SIGPIPE) // like Java
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		if mode == "ignore-all" {
			return
		}
		if mode == "crash-on-stop" {
			gameCrash(savedReport)
		}
		stopping(mode, delay)
		if err := os.WriteFile("saved.txt", []byte("saved"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "testserver:", err)
		}
		os.Exit(143)
	}()

	if err := openLog(); err != nil {
		fmt.Fprintln(os.Stderr, "testserver: log:", err)
		os.Exit(2)
	}
	if paper {
		raw("Applying patches")
		raw("Starting org.bukkit.craftbukkit.Main")
		say("ServerMain/INFO", "[bootstrap] Loading Paper 26.3-277-ver/26.3@1f0289c (2026-12-12T21:58:22Z) for Minecraft 26.3")
	} else {
		raw("Starting net.fabricmc.loader.impl.game.minecraft.BundlerClassPathCapture")
		say("main/INFO", "Loading Minecraft 26.3 with Fabric Loader 0.20.1")
	}
	switch mode {
	case "incompatible-mod":
		incompatibleMod()
		os.Exit(1)
	case "eula":
		say("main/WARN", "Failed to load eula.txt")
		say("main/INFO", "You need to agree to the EULA in order to run the server. Go to eula.txt for more info.")
		os.Exit(0) // like the real one
	case "mod-crash":
		say("main/ERROR", "Failed to start the minecraft server")
		raw("java.lang.RuntimeException: Could not execute entrypoint stage 'main' due to errors, provided by 'foo' at 'no.such.Class'!")
		os.Exit(0) // like the real one
	}
	say("Server thread/INFO", "Starting minecraft server version 26.3")
	say("Server thread/INFO", "Starting Minecraft server on *:25565")
	switch mode {
	case "port-in-use":
		say("Server thread/WARN", "**** FAILED TO BIND TO PORT!")
		say("Server thread/WARN", "The exception was: io.netty.channel.unix.Errors$NativeIoException: bind(..) failed with error(-98): Address already in use")
		say("Server thread/WARN", "Perhaps a server is already running on that port?")
		say("Server thread/ERROR", "Encountered an unexpected exception")
		raw("java.lang.IllegalStateException: Failed to initialize server")
		say("Server thread/INFO", "Stopping server")
		os.Exit(0) // like the real one
	case "crash-early":
		say("Server thread/ERROR", "Encountered an unexpected exception")
		os.Exit(1)
	case "plugin-not-loaded":
		say("Server thread/ERROR", "[ModernPluginLoadingStrategy] Could not load 'plugins/Shop.jar' in 'plugins'")
		raw("org.bukkit.plugin.UnknownDependencyException: Unknown/missing dependency plugins: [Vault]. Please download and install these plugins to run 'Shop'.")
	case "slow":
		say("Server thread/INFO", `<Bob> Done (1.234s)! For help, type "help"`)
		time.Sleep(delay)
		waitGone("hold.start", lateLimit)
	}
	held := loadLists()
	say("Server thread/INFO", `Preparing level "world"`)
	say("Server thread/INFO", `Done (1.234s)! For help, type "help"`)

	switch mode {
	case "crash-later":
		time.Sleep(delay)
		os.Exit(1)
	case "oom":
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "flood":
		flood()
	case "flood-until-told":
		floodUntilTold()
	case "grandchild":
		grandchild()
	}
	console(mode, delay, held)
}

// setting is the environment variable key, or else its value in fake.env.
func setting(key string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return settingIn(".", key)
}

// settingIn is the value of key in the fake.env of dir.
func settingIn(dir, key string) string {
	return valueIn(filepath.Join(dir, "fake.env"), key)
}

// valueIn is the value of key in a file of KEY=value lines.
func valueIn(file, key string) string {
	data, _ := os.ReadFile(file) // none, if it is not there
	for line := range strings.Lines(string(data)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && k == key {
			return v
		}
	}
	return ""
}

// reports stands in for Minecraft's report generator.
func reports(args []string) {
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "testserver: reports:", err)
		os.Exit(1)
	}
	after := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		fail(errors.New("no " + flag))
		return ""
	}
	jar, output := after("-jar"), after("--output")
	server := filepath.Dir(jar)
	for !exists(filepath.Join(server, "mcsctl.json")) {
		if server == filepath.Dir(server) {
			fail(errors.New("no server above " + jar))
		}
		server = filepath.Dir(server)
	}
	calls, err := os.OpenFile(filepath.Join(server, "reports-calls.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fail(err)
	}
	cwd, _ := os.Getwd()
	fmt.Fprintln(calls, os.Getpid(), cwd, strings.Join(args, " "))
	calls.Close()
	if err := os.MkdirAll(filepath.Join("libraries", "com"), 0o755); err != nil {
		fail(err)
	}
	switch settingIn(server, "FAKE_REPORTS") {
	case "fail":
		fail(errors.New("Error: Unable to access jarfile"))
	case "hang":
		fmt.Println("Starting provider: commands")
		time.Sleep(time.Minute)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Join(output, "reports"), 0o755); err != nil {
		fail(err)
	}
	for _, name := range []string{"commands.json", "registries.json"} {
		data, err := os.ReadFile(filepath.Join(os.Getenv("FAKE_FIXTURES"), name))
		if err == nil {
			err = os.WriteFile(filepath.Join(output, "reports", name), data, 0o644)
		}
		if err != nil {
			fail(err)
		}
	}
}

// stopping prints what Minecraft prints when it stops. Only slow-stop takes its time.
func stopping(mode string, delay time.Duration) {
	say("Server thread/INFO", "Stopping server")
	say("Server thread/INFO", "Saving players")
	if mode != "slow-stop" {
		say("Server thread/INFO", "Saving worlds")
		return
	}
	time.Sleep(delay / 4)
	waitGone("hold.players", lateLimit)
	for _, name := range readPlayers() {
		say("Server thread/INFO", name+" lost connection: Server closed")
		say("Server thread/INFO", "System chat: "+name+" left the game")
	}
	say("Server thread/INFO", "Saving worlds")
	say("Server thread/INFO", "Saving chunks for level 'ServerLevel[world]'/minecraft:overworld")
	time.Sleep(delay - delay/4)
	waitGone("hold.world", lateLimit)
}

// tell is the command tellraw, for everybody.
func tell(rest string) {
	var message struct{ Text string }
	if err := json.Unmarshal([]byte(strings.TrimPrefix(rest, "@a ")), &message); err != nil || !strings.HasPrefix(rest, "@a ") {
		say("Server thread/INFO", "Invalid chat component")
		return
	}
	if len(readPlayers()) == 0 {
		say("Server thread/INFO", "System chat: No player was found")
		return
	}
	told(message.Text)
}

func told(text string) {
	f, err := os.OpenFile("told.txt", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
		return
	}
	defer f.Close()
	fmt.Fprintln(f, time.Now().UnixMilli(), text)
}

func inheritedThings() string {
	var b strings.Builder
	for fd := 3; fd < 256; fd++ {
		// With close-on-exec it is of this process, like the one of Go's runtime.
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err == nil && flags&unix.FD_CLOEXEC == 0 {
			fmt.Fprintln(&b, "file", fd)
		}
	}
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "MCSCTL_HANDOFF") {
			fmt.Fprintln(&b, v)
		}
	}
	return b.String()
}

func lockDir() *os.File {
	f, err := os.OpenFile("testserver.lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		os.WriteFile("two-servers.txt", []byte(err.Error()), 0o644)
		fmt.Fprintln(os.Stderr, "testserver: lock:", err)
		os.Exit(2)
	}
	return f
}

// openLog rotates the log of the last time, if there is one, and starts another.
func openLog() error {
	const latest = "logs/latest.log"
	if err := os.MkdirAll("logs", 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(latest)
	if err == nil {
		name := ""
		for i := 1; ; i++ {
			name = fmt.Sprintf("logs/%s-%d.log", time.Now().Format(time.DateOnly), i)
			if _, err := os.Stat(name + ".gz"); err != nil {
				break
			}
		}
		if err := os.Rename(latest, name); err != nil {
			return err
		}
		f, err := os.Create(name + ".gz")
		if err != nil {
			return err
		}
		z := gzip.NewWriter(f)
		z.Write(data)
		z.Close()
		f.Close()
		os.Remove(name)
	}
	f, err := os.Create(latest)
	output, logOut = io.MultiWriter(f, os.Stdout), f
	return err
}

// console answers commands until it is told to stop.
func console(mode string, delay time.Duration, held *lists) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		cmd, rest, _ := strings.Cut(strings.TrimPrefix(in.Text(), "/"), " ")
		plugged := mode == "other-list"
		if own, ok := strings.CutPrefix(cmd, "minecraft:"); ok && paper {
			cmd, plugged = own, false
		}
		switch cmd {
		case "list":
			if err := waitForLate(lateLimit); err != nil {
				fmt.Fprintln(os.Stderr, "testserver: late.txt still there after", lateLimit)
				os.Exit(1)
			}
			players := readPlayers()
			if plugged { // that of EssentialsX
				say("Server thread/INFO", fmt.Sprintf("There are %d out of maximum 20 players online.", len(players)))
				break
			}
			if rest == "uuids" {
				for i, name := range players {
					players[i] = fmt.Sprintf("%s (%s)", name, held.account(name).UUID)
				}
			}
			say("Server thread/INFO", fmt.Sprintf("System chat: There are %d of a max of 20 players online: %s", len(players), strings.Join(players, ", ")))
		case "log":
			say("Server thread/INFO", rest)
		case "say":
			say("Server thread/INFO", "[Server] "+rest)
		case "tellraw":
			tell(rest)
		case "whitelist", "op", "deop", "ban", "pardon", "kick":
			if mode == "silent-admin" {
				break
			}
			if after, err := os.ReadFile("after-kick.txt"); err == nil && cmd == "kick" {
				held.kickAndThen(rest, string(after))
				break
			}
			held.command(cmd, rest)
		case "noisy": // the answer, in the middle of what the server says by itself
			noise()
			say("Server thread/INFO", rest)
			noise()
		case "noise": // no answer at all
			noise()
		case "slow": // the answer, after a while, as a busy machine gives it
			wait, text, _ := strings.Cut(rest, " ")
			d, _ := time.ParseDuration(wait)
			time.Sleep(d)
			say("Server thread/INFO", text)
		case "trace": // the answer, after a stack trace of another thread
			say("Worker-Main-2/WARN", "Something went wrong")
			fmt.Fprintln(output, "java.lang.IllegalStateException: Saved the game")
			fmt.Fprintln(output, "\tat net.minecraft.Foo.bar(Foo.java:42)")
			say("Server thread/INFO", rest)
			fmt.Fprintln(output, "and a second line of it")
		case "crash":
			os.Exit(1)
		case "exit0":
			os.Exit(0)
		case "crash-report":
			gameCrash(savedReport)
			os.Exit(0) // like the real one
		case "crash-unsaved":
			gameCrash("We were unable to save this crash report to disk.")
			os.Exit(0) // like the real one
		case "crashing":
			gameCrash(savedReport)
		case "stderr":
			fmt.Fprintln(os.Stderr, rest)
		case "half":
			fmt.Print(rest)
		case "long":
			n, _ := strconv.Atoi(rest)
			fmt.Print(strings.Repeat("x", n))
		case "save-off":
			told("save-off")
			say("Server thread/INFO", "Automatic saving is now disabled")
		case "save-all":
			told(strings.TrimSpace("save-all " + rest))
			if mode == "no-save" {
				continue
			}
			saveAll()
		case "save-on":
			told("save-on")
			say("Server thread/INFO", "Automatic saving is now enabled")
		case "stop":
			told("stop")
			if mode == "ignore-stop" || mode == "ignore-all" {
				continue
			}
			if mode == "crash-on-stop" {
				gameCrash(savedReport)
			}
			say("Server thread/INFO", "Stopping the server")
			stopping(mode, delay)
			os.Exit(0)
		default:
			say("Server thread/INFO", "Unknown or incomplete command, see below for error")
		}
	}
	if err := in.Err(); err != nil { // a line too long, or stdin cannot be read
		fmt.Fprintln(os.Stderr, "testserver: console:", err)
	}
	// Minecraft goes on without its console. This does too, but not for long, so that
	// nothing is left behind if the tests are killed.
	life := 15 * time.Second
	if v := setting("FAKE_ORPHAN_LIFE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			fmt.Fprintln(os.Stderr, "testserver:", err)
		} else {
			life = d
		}
	}
	time.Sleep(life)
	os.Exit(1)
}

const lateLimit = 30 * time.Second

// waitForLate logs the lines of late.txt, if there is one, and waits until it is gone or the limit passes.
func waitForLate(limit time.Duration) error {
	data, err := os.ReadFile("late.txt")
	if err == nil && len(data) > 0 {
		for text := range strings.Lines(string(data)) {
			say("Server thread/INFO", strings.TrimSuffix(text, "\n"))
		}
	}
	return waitGone("late.txt", limit)
}

// waitGone waits until there is no file name, or the limit passes.
func waitGone(name string, limit time.Duration) error {
	for deadline := time.Now().Add(limit); exists(name); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.New(name + " still there")
		}
	}
	return nil
}

func readPlayers() []string {
	data, _ := os.ReadFile("players.txt") // nobody, if it is not there
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// saveAll saves the game, which writes the world as the version FAKE_GAME if it is set.
func saveAll() {
	say("Server thread/INFO", "Saving the game (this may take a moment!)")
	if game := setting("FAKE_GAME"); game != "" {
		if err := writeLevel(game); err != nil {
			say("Server thread/ERROR", "Failed to save: "+err.Error())
			return
		}
	}
	say("Server thread/INFO", "System chat: Saved the game") // as Minecraft 26 says it
}

// writeLevel replaces level.dat whole, so that an exit halfway never leaves half of one.
func writeLevel(game string) error {
	if err := os.MkdirAll("world", 0o755); err != nil {
		return err
	}
	next := filepath.Join("world", "level.dat_new")
	f, err := os.Create(next)
	if err != nil {
		return err
	}
	w := gzip.NewWriter(f)
	w.Write(testutil.LevelNBT(game))
	if err := errors.Join(w.Close(), f.Close()); err != nil {
		return err
	}
	return os.Rename(next, filepath.Join("world", "level.dat"))
}

func raw(line string) { fmt.Fprintln(output, line) }

// noise is what Minecraft says by itself, at any moment.
func noise() {
	say("Server thread/INFO", "Saving chunks for level 'ServerLevel[world]'/minecraft:the_end")
	say("Server thread/INFO", "ThreadedAnvilChunkStorage: All dimensions are saved")
	say("Worker-Main-3/INFO", "Preparing spawn area: 83%")
	say("Server thread/WARN", "Can't keep up! Is the server overloaded? Running 2034ms or 40 ticks behind")
	say("Server thread/INFO", "Steve joined the game")
	say("Server thread/INFO", "Steve[/127.0.0.1:50122] logged in with entity id 42 at (0.5, 64.0, 0.5)")
	say("Server thread/INFO", "<Steve> Saved the game")
	say("Server thread/INFO", "[Not Secure] <Steve> hi")
	say("Server thread/INFO", "Steve lost connection: Disconnected")
	say("Server thread/INFO", "Steve left the game")
	say("User Authenticator #1/INFO", "UUID of player Steve is 069a79f4-44e9-4726-a5be-fca90e38aaf5")
}

// say prints a line like Minecraft's logger. source is "thread/LEVEL". Paper
// leaves the thread out of stdout.
func say(source, text string) {
	now := time.Now().Format("15:04:05")
	if !paper {
		fmt.Fprintf(output, "[%s] [%s]: %s\n", now, source, text)
		return
	}
	_, level, _ := strings.Cut(source, "/")
	fmt.Fprintf(logOut, "[%s] [%s]: %s\n", now, source, text)
	fmt.Fprintf(os.Stdout, "[%s %s]: %s\n", now, level, text)
}

const savedReport = "This crash report has been saved to: /srv/minecraft/crash-reports/crash-2026-12-13_22.33.22-server.txt"

// gameCrash prints what Minecraft prints when its server thread fails. It exits
// with code 0 after that.
func gameCrash(report string) {
	say("Server thread/ERROR", "Encountered an unexpected exception")
	raw("java.lang.Error: ticking entity")
	raw("\tat knot//net.minecraft.server.MinecraftServer.runServer(MinecraftServer.java:774)")
	say("Server thread/ERROR", report)
}

func flood() {
	out := bufio.NewWriter(output)
	for i := range floodLines {
		fmt.Fprintf(out, "[00:00:00] [Server thread/INFO]: flood %d\n", i+1)
	}
	out.Flush()
}

// floodUntilTold floods like flood until there is a file flood.stop, with at least
// as many lines, and then says how many it printed. After the first ones it goes a
// little slower, so that it lasts without so many lines.
func floodUntilTold() {
	out := bufio.NewWriter(output)
	n := 0
	for n < floodMost && (n < floodLines || n%1000 != 0 || !exists("flood.stop")) {
		if n >= floodLines && n%1000 == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		n++
		fmt.Fprintf(out, "[00:00:00] [Server thread/INFO]: flood %d\n", n)
	}
	fmt.Fprintf(out, "[00:00:00] [Server thread/INFO]: the flood ends after %d lines\n", n)
	out.Flush()
}

func exists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// grandchild leaves behind a process that keeps stdout open, and its PID in
// grandchild.pid.
func grandchild() {
	self, err := os.Executable()
	if err == nil {
		cmd := exec.Command(self)
		cmd.Env = append(os.Environ(), "FAKE_MODE=hold-stdout")
		cmd.Stdout = os.Stdout
		if err = cmd.Start(); err == nil {
			err = os.WriteFile("grandchild.pid", fmt.Append(nil, cmd.Process.Pid), 0o644)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
		os.Exit(2)
	}
	say("Server thread/INFO", "grandchild ready")
}

// incompatibleMod prints what Fabric Loader 0.20.1 prints for a missing mod.
func incompatibleMod() {
	say("main/WARN", "Mod resolution failed")
	say("main/ERROR", "Incompatible mods found!")
	for _, l := range []string{
		"net.fabricmc.loader.impl.FormattedException: Some of your mods are incompatible with the game or each other!",
		"A potential solution has been determined, this may resolve your problem:",
		"\t - Install fabric-api, version 0.100 or later.",
		"More details:",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 requires version 0.100 or later of fabric-api, which is missing!",
		"\tat net.fabricmc.loader.impl.FormattedException.ofLocalized(FormattedException.java:51)",
		"\tat net.fabricmc.loader.impl.FabricLoaderImpl.load(FabricLoaderImpl.java:207)",
	} {
		raw(l)
	}
}
