#!/usr/bin/env bash
# The Xcode lanes of the native app (docs/quality-and-testing.md §5.1).
# scripts/native-check.sh runs them in a detached worktree; the Makefile's
# native-* targets run them in the working copy.
#
# Usage: scripts/native-xcode.sh <action>
#
#   helper         build the Go helper the app bundles (build/helper/taskline)
#   generate       generate apps/macos/Taskline.xcodeproj with XcodeGen
#   build          clean Debug build of the app, the unit tests, the
#                  notification tests and their hosts, and the UI tests;
#                  fails on any compiler or linker warning; keeps the log
#                  for lint
#   lint           swift format lint and SwiftLint lint and analyze, strict
#   strings        the String Catalog against the strings the build extracted
#   unit-tsan      unit tests under Thread Sanitizer, with the bundled helper
#   unit-asan      unit tests under Address Sanitizer, with the bundled helper
#   notifications  the notification smoke tests in the two test hosts; posts
#                  a notification, takes no keyboard or mouse
#   notifications-setup
#                  asks once for each test host's notification permission
#                  (make native-notifications-setup; the owner answers)
#   performance    cold start and idle resources of the Release build with
#                  the test identifier; opens the app behind the front app
#   ui             XCUITest workflows against the app built with the test
#                  identifier; CI runs them in the native-ui job, and on a
#                  Mac in use they take over its keyboard and mouse
#                  (make native-ui). For the run it
#                  selects and holds a keyboard layout that types ASCII and
#                  selects the previous input source again when it ends
#   screenshots    the README screenshots (docs/screenshots): ScreenshotTests
#                  in light and then dark mode, which it sets for the system
#                  and sets back when it ends, against demo stores in English
#                  and Russian; takes over the keyboard and mouse like ui,
#                  then optimizes the PNG files with oxipng and encodes the
#                  animations (scripts/screenshots.py)
#   helper-repro   build the helper twice from empty caches and compare
#   verify-release compare helper builds, then install and exercise Release
#                  in isolation, recording the source-build manifest
#   app            Release build of the signed app; prints its path
#   run            Debug build of the app, then open it; it has its own
#                  bundle identifier and the development store
#   min-os-build   Debug build for testing of the app and its unit tests,
#                  copied with the helpers to NATIVE_MIN_OS_DIR, for
#                  min-os-test on the oldest supported macOS
#   min-os-test    on any Xcode: the unit tests of those products without
#                  building, then a launch of their app that waits for the
#                  list and the core and quits it
#
# Exit status: 0 passed, 99 skipped because the subject does not exist yet,
# anything else failed. lint and strings read what build left behind.
#
# Environment:
#   NATIVE_DERIVED_DATA  DerivedData root (default build/native/DerivedData)
#   NATIVE_RESULTS_DIR   logs and .xcresult bundles (default build/native/results)
#   NATIVE_SEED_CACHE    the synthetic stores of performance and ui
#                        (default build/native/perf-seeds)
#   NATIVE_PACKAGE_CACHE the Swift packages Xcode checks out, at the
#                        versions of Package.resolved
#                        (default build/native/SourcePackages)
#   NATIVE_PERF_SIZES    store sizes performance measures (default "0 1000 10000")
#   NATIVE_PERF_RUNS     launches per size (default 5)
#   NATIVE_PERF_IDLE     seconds of the idle sample (default 60)
#   NATIVE_MIN_OS_DIR    the products of min-os-build, which min-os-test
#                        reads (default build/native/min-os)
#   NATIVE_UI_ONLY       ui runs only these test classes or methods,
#                        separated by spaces or commas, such as
#                        "MenuBarTests InspectorTests/testTheDeadlineEditor";
#                        native-check refuses it, since a subset is no
#                        evidence for the native-ui status
#   TASKLINE_DATA_DIR    the store `run` opens (default: the Debug build's,
#                        ~/Library/Application Support/Taskline Dev)
#
# Tests never see the user's store: each run sets TASKLINE_DATA_DIR and
# TASKLINE_RUNTIME_DIR to a new scratch directory, and every test creates
# its own below /tmp as well.
set -Eeuo pipefail

skip=99
# Only skipped() may exit with the skip status; a tool that happens to fail
# with 99 is a failure.
trap '[[ $? -ne $skip ]] || exit 1' ERR

root=$(git rev-parse --show-toplevel)
cd "$root"

app_dir=apps/macos
project=$app_dir/Taskline.xcodeproj
destination='platform=macOS,arch=arm64'
helper=build/helper/taskline
# Another build of the same source, which the upgrade tests install over the
# bundled one; stripping the symbol table is enough to make it differ.
helper_next=build/helper/taskline-next
sources=("$app_dir/Share" "$app_dir/Taskline" "$app_dir/TasklineKit" "$app_dir/TasklineKitTests" "$app_dir/NotificationHost"
	"$app_dir/NotificationTests" "$app_dir/TasklineUITests" "$app_dir/Tools")
# Every scheme, so a build covers every target: the app and its unit tests,
# the notification smoke tests and the UI tests.
schemes=(Taskline Notifications TasklineUITests)
# The bundle identifier of the app the UI tests and the performance lane
# drive: another app to the system than the release app, a Debug build and
# the notification hosts, with defaults, saved windows and permissions of
# its own. It needs no notification permission. Under it the app opens only
# the store TASKLINE_DATA_DIR names (CorePaths.appEnvironment).
ui_app_id=com.stokaro.taskline.test.ui
derived=${NATIVE_DERIVED_DATA:-$root/build/native/DerivedData}
results=${NATIVE_RESULTS_DIR:-$root/build/native/results}
packages=${NATIVE_PACKAGE_CACHE:-$root/build/native/SourcePackages}
min_os_dir=${NATIVE_MIN_OS_DIR:-$root/build/native/min-os}

scratch=()
# The ui lane's input source tool, the input source it selects again when
# it ends, the one that was current before the lane began, and the process
# that holds the layout meanwhile (select_ascii_layout).
input_source=
previous_layout=
saved_layout=
hold_pid=
hold_log=
# The system appearance, dark mode true or false, before the screenshots
# lane switched it, which cleanup sets again (restore_appearance).
saved_dark_mode=
# Background processes a lane started, such as a log stream.
background=()
# Command lines of processes that a lane started but that are not its
# children: the app that the performance lane opens with open(1), the app
# under test that XCTest starts, and the core each app starts.
opened=()
cleanup() {
	local dir pid pattern
	stop_xcodebuild
	restore_layout || true
	restore_appearance || true
	for pid in ${background[@]+"${background[@]}"}; do
		kill "$pid" 2>/dev/null || true
	done
	for pattern in ${opened[@]+"${opened[@]}"}; do
		pkill -KILL -f "$pattern" 2>/dev/null || true
	done
	settle_layout || true
	for dir in ${scratch[@]+"${scratch[@]}"}; do
		rm -rf "$dir"
	done
}
trap cleanup EXIT

# Ends an xcodebuild that the lane runs, before cleanup selects the previous
# keyboard layout again: on SIGTERM, bash runs the EXIT trap at once, while
# xcodebuild, its child, would go on running tests that type.
stop_xcodebuild() {
	local i
	pkill -TERM -P $$ -x xcodebuild 2>/dev/null || return 0
	for ((i = 0; i < 100; i++)); do
		pgrep -P $$ -x xcodebuild >/dev/null || return 0
		sleep 0.2
	done
	pkill -KILL -P $$ -x xcodebuild 2>/dev/null || true
}

die() {
	echo "native-xcode: $*" >&2
	exit 1
}

note() { echo "    $*"; }

# count_passed LOG sets passed_tests to the number of tests of the passing
# Swift Testing run in LOG. A run of no test passes too, so it fails
# without a run or with a run of no test.
count_passed() {
	passed_tests=$(sed -nE 's/.*Test run with ([0-9]+) tests? in [0-9]+ suites? passed.*/\1/p' "$1" | tail -1)
	[[ -n $passed_tests ]] || die "no passing Swift Testing run in $1"
	((passed_tests >= 1)) || die "the Swift Testing run in $1 passed without a test"
}

# metrics_predicate <bundle>: the timings that the app in bundle logs
# (Taskline/Metrics.swift), and no other process's: the owner's Taskline or
# another build logs the same lines. The bundle need not exist yet; its path
# is matched with and without the /private prefix that /tmp and /var have.
metrics_predicate() {
	local path=${1#/private}
	printf '%s' 'subsystem == "com.stokaro.taskline" AND category == "metrics" AND ' \
		"(processImagePath BEGINSWITH \"$path/\" OR processImagePath BEGINSWITH \"/private$path/\")"
}

# first_pid <pattern>: the lowest process ID whose command line matches
# pattern, or nothing. No pipe, so neither pipefail nor SIGPIPE can end the
# lane without a message.
first_pid() {
	local pids
	pids=$(pgrep -f "$1") || return 0
	echo "${pids%%$'\n'*}"
}

# check_leftovers <pattern> <pids before>: kills the processes whose command
# line matches pattern and that were not running before the run, and fails
# the lane if there were any. A process the owner or another lane runs is
# left alone.
check_leftovers() {
	local pattern=$1 before=$2 pid found=()
	while read -r pid; do
		[[ -n $pid ]] || continue
		grep -qx "$pid" <<<"$before" || found+=("$pid")
	done < <(pgrep -f "$pattern" || true)
	((${#found[@]} == 0)) && return 0
	kill -KILL "${found[@]}" 2>/dev/null || true
	die "a test left a helper running (process ${found[*]})"
}

skipped() {
	note "skipped: $*"
	exit "$skip"
}

need() {
	command -v "$1" >/dev/null || die "$1 is not on PATH; run through \`mise exec --\`, which installs the version mise.toml pins"
}

# The Xcode in .xcode-version, so a toolchain upgrade is an explicit change.
check_xcode() {
	local want have
	want=$(tr -d '[:space:]' <.xcode-version)
	have=$(xcodebuild -version 2>/dev/null | sed -n 's/^Xcode //p') || true
	[[ -n $have ]] || die "Xcode is not installed or not selected (xcode-select -p: $(xcode-select -p 2>/dev/null || echo none))"
	[[ $have == "$want" ]] || die "Xcode $have is selected, but .xcode-version pins $want"
}

# Sets scratch_dir to a new directory below /tmp with a short name: socket
# paths below it must stay within the 104-byte limit, which $TMPDIR is too
# long for. It sets a variable rather than printing the path, because a
# command substitution would record the directory for cleanup in a subshell.
new_scratch() {
	scratch_dir=$(mktemp -d /tmp/taskline-native.XXXXXX)
	scratch+=("$scratch_dir")
}

# The UI tests' scratch tree. Xcode runs the UI test runner in App Sandbox,
# and outside its container it may write only below this directory
# (apps/macos/Config/UITests.entitlements), where TestApp keeps each test's
# store. It must be a directory of this user and not a link, so no other
# account can read the stores or move them elsewhere.
ui_scratch_root=/private/tmp/taskline-ui

# Sets scratch_dir to a new directory below the UI tests' scratch tree.
new_ui_scratch() {
	mkdir -m 0700 "$ui_scratch_root" 2>/dev/null || true
	if [ -L "$ui_scratch_root" ] || [ ! -d "$ui_scratch_root" ] || [ ! -O "$ui_scratch_root" ]; then
		die "$ui_scratch_root must be a directory of $(id -un), not a link; remove it and run the lane again"
	fi
	chmod 0700 "$ui_scratch_root"
	scratch_dir=$(mktemp -d "$ui_scratch_root/XXXXXX")
	scratch+=("$scratch_dir")
}

# Runs xcodebuild on scheme with its whole output in log and prints the
# diagnostics and result lines. Swift packages come at the versions pinned
# in the project's Package.resolved, never newer ones, from a checkout
# shared by every DerivedData.
xcb() {
	local scheme=$1 dd=$2 log=$3 rc=0
	shift 3
	mkdir -p "$results"
	local command=(xcodebuild -project "$project" -scheme "$scheme" -destination "$destination" -derivedDataPath "$dd"
		-clonedSourcePackagesDirPath "$packages" -onlyUsePackageVersionsFromResolvedFile "$@")
	if [[ ${CI:-false} == true && $scheme == TasklineUITests && ${!#} == test-without-building ]]; then
		"${command[@]}" 2>&1 | tee "$log" | awk '/Test Case |Test Suite |\*\* [A-Z -]+ \*\*|^accessibility audit, |^ui: / {print; fflush()}' || rc=$?
	else
		"${command[@]}" >"$log" 2>&1 || rc=$?
	fi
	grep -E '(error|warning): |^\s*✘|Test run with|\*\* [A-Z -]+ \*\*' "$log" | awk '!seen[$0]++' | head -100 || true
	note "log: $log"
	return "$rc"
}

build_helper() {
	need go
	mkdir -p "$(dirname "$helper")"
	# The same command as native-check's helper-build-info step, which checks
	# the result carries cgo and not the crosscheck tag (ADR 0001).
	CGO_ENABLED=1 go build -trimpath -o "$helper" ./cmd/taskline
}

build_helper_next() {
	need go
	mkdir -p "$(dirname "$helper_next")"
	CGO_ENABLED=1 go build -trimpath -ldflags=-s -o "$helper_next" ./cmd/taskline
}

generate() {
	need xcodegen
	check_xcode
	xcodegen generate --spec "$app_dir/project.yml" --quiet
}

# Swift 6 does not turn every diagnostic group into an error under
# SWIFT_TREAT_WARNINGS_AS_ERRORS (#SendableMetatypes is one), and linker
# warnings are never errors, so any warning left in a log fails the lane.
# The App Intents metadata note about a framework the app does not use is
# not a diagnostic of this code.
check_warnings() {
	local warnings
	warnings=$(grep -E 'warning: ' "$1" |
		grep -vE 'appintentsmetadataprocessor\[[0-9:]+\] warning: Metadata extraction skipped' |
		awk '!seen[$0]++' || true)
	if [[ -n $warnings ]]; then
		echo "$warnings" >&2
		die "the build printed warnings ($1)"
	fi
}

build() {
	build_helper
	generate
	local dd=$derived/debug log=$results/build.log name
	# From scratch, so the log holds every compiler invocation the analyzer
	# needs and every warning is printed again. One log per scheme, joined
	# for the analyzer.
	rm -rf "$dd"
	mkdir -p "$results"
	: >"$log"
	for name in "${schemes[@]}"; do
		xcb "$name" "$dd" "$results/build-$name.log" -configuration Debug build-for-testing
		cat "$results/build-$name.log" >>"$log"
	done
	check_warnings "$log"
	check_private_display "$dd/Build/Products/Debug/Taskline.app"
	check_intents "$dd/Build/Products/Debug/Taskline.app"
}

# check_intents APP fails unless the build wrote the App Intents metadata
# that Shortcuts, Spotlight and Siri read from the bundle: the Capture Task
# and Complete Task intents, the task entity and an App Shortcut for each
# intent (Taskline/Intents/TaskIntents.swift).
check_intents() {
	local metadata=$1/Contents/Resources/Metadata.appintents/extract.actionsdata
	[[ -f $metadata ]] || die "the app has no App Intents metadata at $metadata"
	python3 -I - "$metadata" <<'PY' || die "the App Intents metadata of the app is incomplete ($metadata)"
import json, sys

with open(sys.argv[1], encoding="utf-8") as f:
    data = json.load(f)
text = json.dumps(data)
wanted = ["CaptureTaskIntent", "CompleteTaskIntent", "TaskEntity", "TaskEntityQuery"]
missing = [name for name in wanted if name not in text]
shortcuts = data.get("autoShortcuts") or []
intents = {s.get("actionIdentifier") for s in shortcuts if isinstance(s, dict)}
if missing or not {"CaptureTaskIntent", "CompleteTaskIntent"} <= intents:
    print(f"native-xcode: missing {missing}; App Shortcuts for {sorted(i for i in intents if i)}; "
          f"top-level keys {sorted(data)}", file=sys.stderr)
    sys.exit(1)
PY
	note "App Intents: Capture Task and Complete Task with their App Shortcuts"
}

# check_private_display APP fails unless CGVirtualDisplay, a private API that
# only the screenshot tests use, is named by no source but
# TasklineUITests/Support/VirtualDisplay.swift, and by no file of APP, its
# helper included.
check_private_display() {
	local spi=$app_dir/TasklineUITests/Support/VirtualDisplay.swift named
	named=$(git grep -l -I CGVirtualDisplay -- apps cmd internal api || true)
	[[ $named == "$spi" ]] || die "only $spi may name CGVirtualDisplay; named in: ${named:-no file}"
	[[ -d $1 ]] || die "no app at $1"
	! grep -rlaq CGVirtualDisplay "$1" || die "the app references CGVirtualDisplay: $(grep -rla CGVirtualDisplay "$1" | head -3)"
}

lint() {
	need swiftlint
	local log=$results/build.log
	[[ -f $log ]] || die "no build log at $log; run \`scripts/native-xcode.sh build\` first, the analyzer reads it"
	note "swift format lint --strict ($(xcrun swift format --version))"
	xcrun swift format lint --strict --recursive --parallel --configuration "$app_dir/.swift-format" "${sources[@]}"
	note "swiftlint lint --strict ($(swiftlint version))"
	(cd "$app_dir" && swiftlint lint --strict --quiet --no-cache --config .swiftlint.yml)
	note "swiftlint analyze --strict"
	analyzer_log "$log" "$results/analyze.log"
	(cd "$app_dir" && swiftlint analyze --strict --quiet --config .swiftlint.yml --compiler-log-path "$results/analyze.log")
}

# swiftlint analyze runs SourceKit in its own process and indexes several
# files at once. Each index request expands the macros (@Test, @Observable)
# through the in-process plugin server, whose source cache is not
# thread-safe, and about every second run crashed in it. The analyzer
# therefore reads a copy of the build log in which swift-plugin-server
# processes serve both macro directories: the test target's -plugin-path
# and the toolchain's default one.
analyzer_log() {
	local server
	server=$(xcrun --find swift-plugin-server)
	python3 -I - "$1" "$2" "$server" <<'PY'
import re, sys
source, target, server = sys.argv[1:4]
# The log escapes spaces in paths with a backslash, as a shell would read them.
escape = lambda path: re.sub(r"([\\ ])", r"\\\1", path)
host = server.removesuffix("/bin/swift-plugin-server") + "/lib/swift/host/plugins"
token = r"((?:\\.|[^\s\\])+)"
with open(source, encoding="utf-8", errors="surrogateescape") as f, \
        open(target, "w", encoding="utf-8", errors="surrogateescape") as out:
    invocations = 0
    for line in f:
        if "swiftc" in line and " -module-name " in line:
            invocations += 1
            line = re.sub(r"-plugin-path " + token, lambda m: f"-external-plugin-path {m[1]}#{escape(server)}", line)
            line = line.replace(" -module-name ", f" -external-plugin-path {escape(host)}#{escape(server)} -module-name ", 1)
        out.write(line)
if invocations == 0:
    sys.exit(f"native-xcode: no swiftc invocations in {source}")
PY
}

strings_check() {
	local dir=$derived/debug/Build/Intermediates.noindex/Taskline.build/Debug/Taskline.build
	[[ -d $dir ]] || die "no build at $dir; run \`scripts/native-xcode.sh build\` first"
	python3 -I scripts/check-string-catalog.py "$app_dir/Taskline/Localizable.xcstrings" "$dir"
}

# unit <name> <xcodebuild sanitizer option> <runtime library>
unit() {
	local name=$1 option=$2 runtime=$3
	build_helper
	build_helper_next
	generate
	local dd=$derived/$name log=$results/unit-$name.log bundle=$results/unit-$name.xcresult run
	local bundled=$dd/Build/Products/Debug/Taskline.app/Contents/Helpers/taskline
	local tests=$dd/Build/Products/Debug/TasklineKitTests.xctest/Contents/MacOS/TasklineKitTests
	new_scratch
	run=$scratch_dir
	mkdir -m 0700 "$run/data" "$run/run"
	rm -rf "$bundle"
	# The real-helper tests run the helper the app bundles, signed as it
	# ships, and fail instead of skipping when it is missing. The app is
	# built without the debug dylib that Xcode adds for previews: its stub
	# executable gets -rpath @executable_path from Xcode and again from the
	# sanitizer's link options, and ld warns about the duplicate. The unit
	# tests have no host app, so nothing they run changes.
	TASKLINE_DATA_DIR=$run/data TASKLINE_RUNTIME_DIR=$run/run \
		TEST_RUNNER_TASKLINE_DATA_DIR=$run/data TEST_RUNNER_TASKLINE_RUNTIME_DIR=$run/run \
		TEST_RUNNER_TASKLINE_TEST_HELPER=$bundled TEST_RUNNER_TASKLINE_TEST_HELPER_NEXT=$root/$helper_next \
		TEST_RUNNER_TASKLINE_REQUIRE_HELPER=1 \
		xcb Taskline "$dd" "$log" -configuration Debug "$option" YES ENABLE_DEBUG_DYLIB=NO \
		-resultBundlePath "$bundle" test
	# The sanitizer build links the app and the tests again, so it gets the
	# same check as the build lane.
	check_warnings "$log"
	otool -L "$tests" | grep -q "$runtime" || die "the test bundle does not link $runtime"
	count_passed "$log"
	note "$passed_tests tests passed"
	if grep -E '^[^ ]* Test .* skipped' "$log"; then
		die "tests were skipped"
	fi
	# A process may show the path with or without the /private prefix of
	# /tmp and /var, so the match is on the rest of it.
	# The upgrade tests run the helper and an MCP bridge from a copy in
	# their scratch directory, /tmp/tl-*.
	local pattern
	for pattern in "${bundled#/private} core serve-local" \
		'tmp/tl-[A-Za-z0-9]+/Taskline\.app/Contents/Helpers/taskline (core serve-local|mcp --client)'; do
		if pgrep -f "$pattern" >/dev/null; then
			pkill -KILL -f "$pattern" || true
			die "a test left a helper running"
		fi
	done
}

# XCTest types a character with the key that produces it in the current
# keyboard layout, and a layout without Latin letters, such as Russian, has
# them only with Command held: typeText("Renew") then presses Command+W,
# which closes the window under test. So the ui lane selects a layout that
# types ASCII for the run (apps/macos/Tools/input-source.swift) and holds
# it while the tests run: with "Automatically switch to a document's input
# source" on, macOS selects a window's own last source when the window
# becomes active, and the tests activate the Finder and open windows. The
# previous input source comes back when the tests end, or from cleanup on
# any other exit. Only SIGKILL skips that (the holding process then ends
# by itself); the lane prints the identifier to select again by hand.
select_ascii_layout() {
	local selected
	new_scratch
	xcrun --sdk macosx swiftc -swift-version 6 -O -warnings-as-errors -o "$scratch_dir/input-source" \
		"$app_dir/Tools/input-source.swift"
	input_source=$scratch_dir/input-source
	previous_layout=$("$input_source" current)
	[[ -n $previous_layout ]] || die "no current keyboard input source"
	saved_layout=$previous_layout
	# On a failure the previous source stays recorded: selecting it again
	# is harmless if nothing changed.
	selected=$("$input_source" ascii) || die "no keyboard layout that types ASCII could be selected"
	hold_log=$scratch_dir/held
	"$input_source" hold "$selected" >"$hold_log" 2>&1 &
	hold_pid=$!
	# The hold fails at once when it cannot select the source.
	sleep 0.5
	if ! kill -0 "$hold_pid" 2>/dev/null; then
		wait "$hold_pid" || true
		hold_pid=
		die "keyboard: holding $selected failed: $(<"$hold_log")"
	fi
	if [[ $selected == "$previous_layout" ]]; then
		note "keyboard: $selected types ASCII; held for the tests"
		previous_layout=
	else
		note "keyboard: selected and held $selected for the tests instead of $previous_layout, which comes back when they end"
		note "keyboard: if the lane is killed, select it again with System Settings > Keyboard > Input Sources"
	fi
}

restore_layout() {
	local i status=0
	if [[ -n $hold_pid ]]; then
		kill "$hold_pid" 2>/dev/null || true
		for ((i = 0; i < 25; i++)); do
			kill -0 "$hold_pid" 2>/dev/null || break
			sleep 0.2
		done
		kill -KILL "$hold_pid" 2>/dev/null || true
		wait "$hold_pid" 2>/dev/null || status=$?
		hold_pid=
		if ((status != 0)); then
			note "keyboard: holding the layout failed during the tests: $(<"$hold_log")"
		elif [[ -s $hold_log ]]; then
			note "keyboard: $(<"$hold_log") while the tests ran"
		fi
	fi
	[[ -n $previous_layout && -n $input_source ]] || return 0
	local layout=$previous_layout
	previous_layout=
	if "$input_source" select "$layout"; then
		note "keyboard: selected $layout again"
	else
		echo "native-xcode: could not select the keyboard input source $layout again; select it by hand" >&2
		return 1
	fi
}

# Once the app under test has ended, another window becomes active, and
# with "Automatically switch to a document's input source" on, macOS may
# select that window's own last source: after a lane stopped with SIGTERM
# had selected the previous source again, U.S. was current a minute later.
# So cleanup looks again once the windows have settled, and selects the
# source of before the lane again if it changed.
settle_layout() {
	[[ -n $saved_layout && -x $input_source ]] || return 0
	local layout=$saved_layout current
	saved_layout=
	sleep 2
	current=$("$input_source" current) || return 1
	if [[ $current == "$layout" ]]; then
		note "keyboard: $layout is still selected after the tests"
	elif "$input_source" select "$layout"; then
		note "keyboard: $current was selected after the tests instead of $layout; selected $layout again"
	else
		echo "native-xcode: $current was selected after the tests, and $layout could not be selected again; select it by hand" >&2
		return 1
	fi
}

# The -only-testing options of NATIVE_UI_ONLY, in ui_only, and its names.
ui_only=()
ui_names=()
ui_subset() {
	local names name only=${NATIVE_UI_ONLY:-}
	[[ $only != *$'\n'* ]] || die "NATIVE_UI_ONLY: put the names on one line"
	read -ra names <<<"${only//,/ }"
	for name in ${names[@]+"${names[@]}"}; do
		[[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*(/[A-Za-z_][A-Za-z0-9_]*)?$ ]] ||
			die "NATIVE_UI_ONLY: \"$name\" is neither a test class nor Class/testMethod"
		ui_only+=("-only-testing:TasklineUITests/$name")
		ui_names+=("$name")
	done
	((${#ui_only[@]} == 0)) || note "only: ${names[*]}"
}

# The UI tests drive the app with its test identifier. Each test keeps its
# store below a new directory of the UI tests' scratch tree, which the
# runner gets as TASKLINE_UI_SCRATCH; the app never sees the real store or
# a Debug build's.
# The UI tests press a global shortcut and type into the app in front. A
# Taskline app that runs meanwhile, the release app, a development build or
# any other, would take the shortcut too and could capture the tests' text
# into its own store, so the lane does not start while one runs.
refuse_running_taskline() {
	local running
	running=$(pgrep -lf '\.app/Contents/MacOS/(Taskline|TasklineNotifications[A-Za-z]+)( |$)' || true)
	if [ -n "$running" ]; then
		echo "native-ui: quit every Taskline app first. The UI tests press a global shortcut, which a running" >&2
		echo "Taskline would also take, and it could save the tests' text into its own store:" >&2
		echo "$running" >&2
		exit 1
	fi
}

ui() {
	refuse_running_taskline
	ui_subset
	build_helper
	generate
	local dd=$derived/ui log=$results/ui.log build_log=$results/ui-build.log bundle=$results/ui.xcresult base stream name
	local app=$dd/Build/Products/Debug/Taskline.app
	local bundled=$app/Contents/Helpers/taskline
	local metrics=$results/ui-metrics.log summary=$results/ui-metrics.txt tests=0
	local leftover="${bundled#/private} core serve-local" before warm
	# A run that ends early, on SIGTERM or a failed launch, can leave them.
	opened+=("${app#/private}/Contents/MacOS/Taskline( |$)" "$leftover")
	new_ui_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/run"
	# MenuPerformanceTests opens the menu and SearchPerformanceTests searches
	# over 10,000 tasks, as docs/product.md budgets them, from a copy of the
	# performance lane's store (TestApp).
	seed_template 10000
	mkdir -p "$base/seeds/tasks-10000"
	cp "$template_dir/taskline.sqlite" "$base/seeds/tasks-10000/"
	# SearchAndRestorationTests scrolls and searches a list of some screens.
	seed_template 100
	mkdir -p "$base/seeds/tasks-100"
	cp "$template_dir/taskline.sqlite" "$base/seeds/tasks-100/"
	# AccessibilityAuditTests audits the states a row can show.
	seed_states "$base/seeds/states"
	seed_proposal "$base/seeds/proposal"
	mkdir -p "$base/seeds/interactions"
	go test -count=1 -run '^TestInteractionFixture$' ./internal/storage/sqlite \
		-args -interaction-fixture "$base/seeds/interactions/taskline.sqlite"
	rm -rf "$bundle"
	# The log stream writes there before xcodebuild makes it.
	mkdir -p "$results"
	# The build alone, so that the warning check reads only the compiler's
	# and linker's diagnostics: during the run XCTest prints warnings of its
	# own, such as one per test that a method "should not be called on the
	# main thread", which no code here can change.
	# The code is optimized as in the release: the lane holds the searches
	# and the cards to the budgets of docs/ux.md, and an unoptimized build
	# would measure the compiler's checks.
	xcb TasklineUITests "$dd" "$build_log" -configuration Debug TASKLINE_BUNDLE_ID="$ui_app_id" \
		SWIFT_OPTIMIZATION_LEVEL=-O SWIFT_COMPILATION_MODE=wholemodule build-for-testing
	check_warnings "$build_log"
	# Again, since an app may have started while the lane built and seeded.
	refuse_running_taskline
	# The menu timings of MenuPerformanceTests, from the app's log.
	log stream --style compact --level info --predicate "$(metrics_predicate "$app")" >"$metrics" 2>/dev/null &
	stream=$!
	background+=("$stream")
	before=$(pgrep -f "$leftover" || true)
	# ScreenshotTests belong to the screenshots lane. Here they would only
	# report themselves as skipped, which fails the lane.
	# CapturePanelTests takes the proposed quick capture shortcut, which the
	# test app keeps in its defaults; each run starts from the proposal.
	defaults delete "$ui_app_id" KeyboardShortcuts_quickCapture >/dev/null 2>&1 || true
	select_ascii_layout
	TEST_RUNNER_TASKLINE_UI_SCRATCH=$base TEST_RUNNER_TASKLINE_UI_APP_ID=$ui_app_id \
		xcb TasklineUITests "$dd" "$log" -configuration Debug TASKLINE_BUNDLE_ID="$ui_app_id" \
		-resultBundlePath "$bundle" ${ui_only[@]+"${ui_only[@]}"} \
		-skip-testing:TasklineUITests/ScreenshotTests test-without-building || tests=$?
	restore_layout
	stop_background "$stream"
	# A name that selects no test runs nothing, which -only-testing accepts.
	for name in ${ui_names[@]+"${ui_names[@]}"}; do
		grep -qF -- "-[TasklineUITests.${name%%/*} ${name#*/}]" "$log" ||
			grep -qF -- "-[TasklineUITests.$name " "$log" ||
			echo "native-xcode: warning: NATIVE_UI_ONLY: $name ran no test" >&2
	done
	# A launch logs its menu openings only when it can see the click: on
	# macOS 27 only a launch with TASKLINE_MENU_TIMING=1, which only
	# MenuPerformanceTests sets (Taskline/Metrics.swift). The first opening
	# in each launch builds the popover and counts as a cold one. Of the
	# warm ones, which docs/product.md budgets, the next three are warm-up
	# runs and the rest are measured (docs/ux.md, section 8).
	sed -nE 's/.*\[([0-9]+):[0-9a-f]+\].*menu-open ms=([0-9.]+).*/\1 \2/p' "$metrics" | awk -v fixture="$seed_fixture" '
		{ k = ++seen[$1] }
		k == 1 { c[++nc] = $2; next }
		k <= 4 { next }
		{ w[++nw] = $2 }
		function sort(a, n,    i, j, t) {
			for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (a[j] < a[i]) { t = a[i]; a[i] = a[j]; a[j] = t }
		}
		function p(a, n, q,    k) {
			k = int(q * n + 0.999999); if (k < 1) k = 1; if (k > n) k = n
			return a[k]
		}
		END {
			print "fixture: " fixture
			if (nc == 0) { print "menu-open: no samples"; exit }
			sort(c, nc)
			printf "menu-open cold p50 %.1f ms, max %.1f ms (%d launches)\n", p(c, nc, 0.5), c[nc], nc
			if (nw == 0) exit
			sort(w, nw)
			printf "menu-open warm p50 %.1f ms, p95 %.1f ms, max %.1f ms (%d openings)\n", p(w, nw, 0.5), p(w, nw, 0.95), w[nw], nw
		}' >"$summary"
	# The searches of SearchPerformanceTests: the first in a launch builds
	# the folded texts and counts as the cold one, the next three are
	# warm-up runs, and the rest are measured against the budget of Find
	# any task, first results under 200 ms (docs/ux.md, section 8).
	sed -nE 's/.*\[([0-9]+):[0-9a-f]+\].*search ms=([0-9.]+).*/\1 \2/p' "$metrics" | awk '
		{ k = ++seen[$1] }
		k == 1 { c[++nc] = $2; next }
		k <= 4 { next }
		{ w[++nw] = $2 }
		function sort(a, n,    i, j, t) {
			for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (a[j] < a[i]) { t = a[i]; a[i] = a[j]; a[j] = t }
		}
		function p(a, n, q,    k) {
			k = int(q * n + 0.999999); if (k < 1) k = 1; if (k > n) k = n
			return a[k]
		}
		END {
			if (nc == 0) exit
			sort(c, nc)
			printf "search cold max %.1f ms (%d launches)\n", c[nc], nc
			if (nw == 0) exit
			sort(w, nw)
			printf "search warm p50 %.1f ms, p95 %.1f ms, max %.1f ms (%d searches)\n", p(w, nw, 0.5), p(w, nw, 0.95), w[nw], nw
		}' >>"$summary"
	# Each search in turn, so a slow one can be told by its place in a word
	# and by what it found: its time, the time when the app got to the new
	# text, and the number of tasks.
	sed -nE 's/.*search ms=([0-9.]+) found=([0-9]+) seen=([0-9.]+).*/\1 (\3) \2/p' "$metrics" |
		paste -sd ';' - | sed 's/;/; /g; s/^./search each, ms (seen) found: &/' >>"$summary"
	# The searches and the cards of ContextPerformanceTests, counted as the
	# searches are: the first in a launch is cold, the next three warm up.
	# CaptureTypingPerformanceTests uses the same sampling rule for edits.
	local metric
	for metric in open-quickly context-card capture-edit action-{panel,capture,complete,undo,park,seen,conflicts}; do
		sed -nE "s/.*\[([0-9]+):[0-9a-f]+\].*$metric ms=([0-9.]+).*/\1 \2/p" "$metrics" | awk -v name="$metric" '
			{ k = ++seen[$1] }
			k == 1 { c[++nc] = $2; next }
			k <= 4 { next }
			{ w[++nw] = $2 }
			function sort(a, n,    i, j, t) {
				for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (a[j] < a[i]) { t = a[i]; a[i] = a[j]; a[j] = t }
			}
			function p(a, n, q,    k) {
				k = int(q * n + 0.999999); if (k < 1) k = 1; if (k > n) k = n
				return a[k]
			}
			END {
				if (nc == 0) exit
				sort(c, nc)
				printf "%s cold max %.1f ms (%d launches)\n", name, c[nc], nc
				if (nw == 0) exit
				sort(w, nw)
				printf "%s warm p50 %.1f ms, p95 %.1f ms, max %.1f ms (%d samples)\n", name, p(w, nw, 0.5), p(w, nw, 0.95), w[nw], nw
			}' >>"$summary"
	done
	sed 's/^/    /' "$summary"
	# After the timings, which a failed test does not make worthless.
	((tests == 0)) || die "xcodebuild failed ($tests); see $log"
	# A run without a test proves nothing, and neither does a skipped one.
	grep -qE 'Executed [1-9][0-9]* tests?, with 0 failures' "$log" || die "no passing XCTest run in $log"
	if grep -E "Test Case '.*' skipped" "$log"; then
		die "tests were skipped"
	fi
	# Every full UI run must supply all seven timings. The shared runner
	# checks the sample count. Rate latency on the designated reference Mac.
	if [[ -z ${NATIVE_UI_ONLY:-} ]]; then
		local count
		for metric in action-{panel,capture,complete,undo,park,seen,conflicts}; do
			count=$(sed -nE "s/^$metric warm .*\(([0-9]+) samples\)\$/\1/p" "$summary")
			[[ ${count:-0} -ge 30 ]] || die "$metric has ${count:-0} of at least 30 measured samples ($metrics)"
		done
	fi
	# The budget is a p95 of 30 measured openings (docs/ux.md, section 8);
	# fewer would make it another number.
	if grep -q "Test Case '-\[TasklineUITests\.MenuPerformanceTests " "$log"; then
		warm=$(sed -nE 's/^menu-open warm .*\(([0-9]+) openings\)$/\1/p' "$summary")
		[[ ${warm:-0} -ge 30 ]] ||
			die "MenuPerformanceTests ran, but the log has ${warm:-0} of its 30 measured menu openings ($metrics)"
	fi
	if grep -q "Test Case '-\[TasklineUITests\.SearchPerformanceTests " "$log"; then
		local searches p95
		searches=$(sed -nE 's/^search warm .*\(([0-9]+) searches\)$/\1/p' "$summary")
		[[ ${searches:-0} -ge 30 ]] ||
			die "SearchPerformanceTests ran, but the log has ${searches:-0} of its 30 measured searches ($metrics)"
		p95=$(sed -nE 's/^search warm .*, p95 ([0-9.]+) ms,.*/\1/p' "$summary")
		awk -v p95="$p95" 'BEGIN { exit !(p95 < 200) }' ||
			die "search p95 is $p95 ms over 10,000 tasks, above the 200 ms budget (docs/ux.md, section 8)"
		# The test types each word of the seeded titles, so every search
		# finds tasks; the app logs how many, since asking XCTest about
		# thousands of rows times out.
		local missed
		missed=$(grep -cE 'search ms=[0-9.]+' "$metrics" || true)
		missed=$((missed - $(grep -cE 'search ms=[0-9.]+ found=[1-9]' "$metrics" || true)))
		((missed == 0)) || die "$missed searches over 10,000 tasks found no task or logged no count ($metrics)"
	fi
	# The edit callback is a separate diagnostic from panel opening and
	# the core acknowledgement after Return. It has no latency budget.
	if grep -q "Test Case '-\[TasklineUITests\.CaptureTypingPerformanceTests " "$log"; then
		local edits
		edits=$(sed -nE 's/^capture-edit warm .*\(([0-9]+) samples\)$/\1/p' "$summary")
		[[ ${edits:-0} -ge 30 ]] ||
			die "CaptureTypingPerformanceTests logged ${edits:-0} of at least 30 measured edits ($metrics)"
	fi
	# Open Quickly is budgeted as Find any task, the card of a recent
	# context at 150 ms (docs/ux.md, section 8), each over 30 samples.
	if grep -q "Test Case '-\[TasklineUITests\.ContextPerformanceTests " "$log"; then
		local name budget samples p95 missed
		while read -r name budget; do
			samples=$(sed -nE "s/^$name warm .*\(([0-9]+) samples\)\$/\1/p" "$summary")
			[[ ${samples:-0} -ge 30 ]] ||
				die "ContextPerformanceTests ran, but the log has ${samples:-0} of its 30 measured $name samples ($metrics)"
			p95=$(sed -nE "s/^$name warm .*, p95 ([0-9.]+) ms,.*/\1/p" "$summary")
			awk -v p95="$p95" -v budget="$budget" 'BEGIN { exit !(p95 < budget) }' ||
				die "$name p95 is $p95 ms over 10,000 tasks, above the $budget ms budget (docs/ux.md, section 8)"
		done <<<$'open-quickly 200\ncontext-card 150'
		missed=$(grep -cE 'open-quickly ms=[0-9.]+' "$metrics" || true)
		missed=$((missed - $(grep -cE 'open-quickly ms=[0-9.]+ found=[1-9]' "$metrics" || true)))
		((missed == 0)) || die "$missed Open Quickly searches over 10,000 tasks found nothing ($metrics)"
	fi
	check_leftovers "$leftover" "$before"
}

# The notification smoke tests run inside two hosts with fixed test
# identifiers: notifications allowed for .test.granted and denied for
# .test.denied. The owner sets both once with notifications-setup (make
# native-notifications-setup). The lane reads each host's permission first,
# so a missing setup fails with the command that fixes it, not with a failed
# test.
notification_hosts=(TasklineNotificationsGranted TasklineNotificationsDenied)

wanted_permission() {
	case $1 in
	*Granted) echo authorized ;;
	*) echo denied ;;
	esac
}

build_notification_hosts() {
	local dd=$1 log=$results/notifications-build.log
	xcb Notifications "$dd" "$log" -configuration Debug build-for-testing
	check_warnings "$log"
}

# permission <dd> <host> <--report-permission|--request-permission>: runs
# the host, which writes the permission to a file and quits, and sets
# permission_status to it. It sets a variable rather than printing, so that
# its scratch directory is cleaned up and a failure ends the lane.
permission_status=
permission() {
	local dd=$1 host=$2 option=$3 file
	new_scratch
	file=$scratch_dir/permission
	"$dd/Build/Products/Debug/$host.app/Contents/MacOS/$host" "$option" "$file" >/dev/null 2>&1 ||
		die "$host did not report its notification permission"
	permission_status=$(tr -d '[:space:]' <"$file")
}

notifications_setup() {
	generate
	local dd=$derived/notifications host want have
	build_notification_hosts "$dd"
	echo "macOS asks once for each test host. Choose Allow for TasklineNotificationsGranted"
	echo "and Don't Allow for TasklineNotificationsDenied."
	for host in "${notification_hosts[@]}"; do
		want=$(wanted_permission "$host")
		permission "$dd" "$host" --request-permission
		have=$permission_status
		[[ $have == "$want" ]] ||
			die "notifications are $have for $host, but the tests need $want; change it in System Settings > Notifications > $host"
		note "$host: $have"
	done
}

notifications() {
	build_helper
	generate
	local dd=$derived/notifications log=$results/notifications.log bundle=$results/notifications.xcresult
	local host want have runs
	build_notification_hosts "$dd"
	for host in "${notification_hosts[@]}"; do
		want=$(wanted_permission "$host")
		permission "$dd" "$host" --report-permission
		have=$permission_status
		[[ $have == "$want" ]] ||
			die "notifications are $have for $host, not $want; run \`mise exec -- make native-notifications-setup\` once"
	done
	rm -rf "$bundle"
	local leftover="${root#/private}/$helper core serve-local" before
	before=$(pgrep -f "$leftover" || true)
	# The hosts start the helper from build/helper, the binary the app
	# bundles before it is signed into the bundle.
	TEST_RUNNER_TASKLINE_TEST_HELPER=$root/$helper \
		xcb Notifications "$dd" "$log" -configuration Debug -resultBundlePath "$bundle" test-without-building
	# Each host runs its own test bundle, so each prints its own summary.
	runs=$(grep -cE 'Test run with [0-9]+ tests? in [0-9]+ suites? passed' "$log" || true)
	[[ $runs -eq ${#notification_hosts[@]} ]] || die "expected a passing run in each host in $log, found $runs"
	if grep -E '^[^ ]* Test .* skipped' "$log"; then
		die "tests were skipped"
	fi
	check_leftovers "$leftover" "$before"
	note "not automated: the click on the banner's Complete button; the tests send the action through the delegate"
}

# Cold start and idle resources of a Release build with the test
# identifier, so the real app's identity is never used, with an empty store
# and with 1,000 and 10,000 synthetic tasks (docs/quality-and-testing.md,
# section 5.3). Each run opens the app in the background (open -g) with a
# copy of the store and the welcome window already seen: nothing takes the
# keyboard or mouse, but the main window opens behind the front app.
# Opening the menu needs a click, so the UI lane measures it
# (MenuPerformanceTests). The numbers go to performance.txt in the results
# directory; docs/measurements/p1-01.md records them.
perf_runs=${NATIVE_PERF_RUNS:-5}
perf_idle=${NATIVE_PERF_IDLE:-60}
read -r -a perf_sizes <<<"${NATIVE_PERF_SIZES:-0 1000 10000}"

# cpu_seconds <pid>: the processor time the process used so far.
cpu_seconds() {
	ps -o time= -p "$1" | awk -F: '{ if (NF == 3) print $1 * 3600 + $2 * 60 + $3; else print $1 * 60 + $2 }'
}

# footprint_mb <pid>: the memory the system charges the process with.
footprint_mb() {
	footprint -p "$1" -f bytes --noCategories 2>/dev/null |
		sed -nE 's/.*Footprint: ([0-9]+) B.*/\1/p' | head -1 | awk '{ printf "%.1f", $1 / 1048576 }'
}

# forget_background <pid>: the process ended, so cleanup must not signal
# its number again.
forget_background() {
	local pid kept=()
	for pid in ${background[@]+"${background[@]}"}; do
		[[ $pid == "$1" ]] || kept+=("$pid")
	done
	background=(${kept[@]+"${kept[@]}"})
}

# stop_background <pid>: ends a process the lane started in the
# background, without the shell's report that a signal ended it.
stop_background() {
	{ kill "$1" && wait "$1"; } 2>/dev/null || true
	forget_background "$1"
}

# seed_key: sets seed_schema to the store schema the helper writes,
# seed_sha to the SHA-256 of scripts/seed-store.py, and seed_fixture to a
# line naming both, which the lanes record as the fixture version
# (docs/quality-and-testing.md, section 2).
seed_schema=
seed_sha=
seed_fixture=
seed_key() {
	local version
	version=$("$root/$helper" version) || die "the helper did not print its version"
	seed_schema=$(sed -nE 's/^store: +schema [0-9]+ to ([0-9]+)$/\1/p' <<<"$version")
	[[ -n $seed_schema ]] || die "the helper printed no store schema"
	seed_sha=$(shasum -a 256 "$root/scripts/seed-store.py") || die "no checksum of scripts/seed-store.py"
	seed_sha=${seed_sha%% *}
	seed_fixture="store schema $seed_schema, scripts/seed-store.py sha256:$seed_sha"
}

# seed_template <count>: sets template_dir to the directory of a store
# with <count> synthetic tasks (scripts/seed-store.py). Every task is a
# durable commit, so 10,000 take minutes; the store is made once for each
# store schema and version of the seed script, and kept in
# NATIVE_SEED_CACHE (default build/native/perf-seeds), which native-check
# points at its main checkout so that its fresh worktrees reuse it. It sets
# a variable rather than printing the path, because in a command
# substitution its scratch directory and core would escape cleanup.
template_dir=
seed_cache=${NATIVE_SEED_CACHE:-$root/build/native/perf-seeds}
seed_template() {
	local count=$1 dir
	seed_key
	dir=$seed_cache/schema-$seed_schema-seed-${seed_sha:0:16}-tasks-$count
	if [[ ! -f $dir/taskline.sqlite ]]; then
		note "seeding a store with $count tasks, once for $seed_fixture"
		rm -rf "$dir.partial"
		seed_script "$dir.partial" "$count"
		mv "$dir.partial" "$dir"
	fi
	template_dir=$dir
}

# seed_script <dir> <argument>...: writes to dir a store that
# scripts/seed-store.py filled with its arguments, through a core of its own
# on a scratch store.
seed_script() {
	local dir=$1 base core sock
	shift
	new_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/data" "$base/run"
	TASKLINE_DATA_DIR=$base/data TASKLINE_RUNTIME_DIR=$base/run \
		"$root/$helper" core serve-local >"$base/core.log" 2>&1 &
	core=$!
	background+=("$core")
	sock=$(TASKLINE_DATA_DIR=$base/data TASKLINE_RUNTIME_DIR=$base/run "$root/$helper" status |
		sed -n 's/^socket: //p')
	[[ -n $sock ]] || die "the helper printed no socket path"
	python3 -I "$root/scripts/seed-store.py" "$sock" "$@"
	kill -TERM "$core"
	wait "$core" || die "the seeding core failed to stop; see $base/core.log"
	forget_background "$core"
	# A clean stop checkpoints the write-ahead log into the database file,
	# which is then the whole store.
	[[ ! -e $base/data/taskline.sqlite-wal ]] || die "the seeding core left a write-ahead log"
	mkdir -p "$dir"
	cp "$base/data/taskline.sqlite" "$dir/"
}

# seed_states <dir>: writes to dir a store with one task in each state that
# changes how a row looks, which AccessibilityAuditTests audits
# (TestApp.Seed.states): overdue, urgent and high urgency, and two plain
# open tasks, one for the test to complete. Five creates through the
# helper's command line take no time, so the store is made for every run.
seed_states() {
	local dir=$1 base core tries=0
	new_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/data" "$base/run"
	local cli=(env "TASKLINE_DATA_DIR=$base/data" "TASKLINE_RUNTIME_DIR=$base/run" "$root/$helper")
	"${cli[@]}" core serve-local >"$base/core.log" 2>&1 &
	core=$!
	background+=("$core")
	# Until the core listens, a command says that none runs.
	until "${cli[@]}" task list >/dev/null 2>&1; do
		((++tries < 100)) || die "the seeding core did not start; see $base/core.log"
		sleep 0.1
	done
	"${cli[@]}" task add --due 2026-01-15 --tz UTC Renew the passport >/dev/null
	"${cli[@]}" task add --urgency urgent Pay the electricity bill >/dev/null
	"${cli[@]}" task add --urgency high Call the plumber >/dev/null
	"${cli[@]}" task add Water the plants >/dev/null
	"${cli[@]}" task add Book the dentist >/dev/null
	kill -TERM "$core"
	wait "$core" || die "the seeding core failed to stop; see $base/core.log"
	forget_background "$core"
	[[ ! -e $base/data/taskline.sqlite-wal ]] || die "the seeding core left a write-ahead log"
	mkdir -p "$dir"
	cp "$base/data/taskline.sqlite" "$dir/"
}

# seed_proposal <dir>: writes to dir a store whose Inbox has a proposal to
# review, for ProposalUITests (TestApp.Seed.proposal). Only a scan of a
# connected source makes a proposal, and this lane reaches no source, so
# the helper registers the source and, once its core stopped, a script
# writes what the first scan of one issue would leave: the evidence with
# its first revision and version, and the proposal of a new task
# (internal/storage/migrations/0021_source_collection.sql).
seed_proposal() {
	local dir=$1 base core tries=0
	new_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/data" "$base/run"
	local cli=(env "TASKLINE_DATA_DIR=$base/data" "TASKLINE_RUNTIME_DIR=$base/run" "$root/$helper")
	"${cli[@]}" core serve-local >"$base/core.log" 2>&1 &
	core=$!
	background+=("$core")
	# Until the core listens, a command says that none runs.
	until "${cli[@]}" task list >/dev/null 2>&1; do
		((++tries < 100)) || die "the seeding core did not start; see $base/core.log"
		sleep 0.1
	done
	"${cli[@]}" task add Water the plants >/dev/null
	"${cli[@]}" source add github ada@example.org acme/web >/dev/null
	kill -TERM "$core"
	wait "$core" || die "the seeding core failed to stop; see $base/core.log"
	forget_background "$core"
	python3 -I - "$base/data/taskline.sqlite" "Fix the broken login link" <<'PY'
import datetime, hashlib, sqlite3, sys, uuid

path, title = sys.argv[1:]
external_id, version, at = "acme/web#41", "2026-01-15T09:00:00Z", "2026-01-15T09:00:00.000000Z"
store = sqlite3.connect(f"file:{path}?mode=rw", uri=True)
store.execute("PRAGMA foreign_keys = ON")
with store:
    [(workspace, connection)] = store.execute("SELECT workspace_id, id FROM source_connections")
    [(resource,)] = store.execute("SELECT resource FROM source_connection_resources")
    evidence, fingerprint = str(uuid.uuid4()), hashlib.sha256(title.encode()).hexdigest()
    # domain.NewTaskDedupeKey names the object, whatever its version.
    dedupe_key = f"new_task:{connection}:{hashlib.sha256(external_id.encode()).hexdigest()}"

    def insert(table, **values):
        values["workspace_id"] = workspace
        store.execute(
            f"INSERT INTO {table} ({', '.join(values)}) VALUES ({', '.join('?' * len(values))})", tuple(values.values()))

    insert(
        "source_evidence", id=evidence, connection_id=connection, external_id=external_id, resource=resource, revision=1,
        version=version, fingerprint=fingerprint, kind="issue", url="https://github.com/acme/web/issues/41", title=title,
        body="A synthetic issue.", body_truncated=0, status="open", participants="[]", attributes="[]",
        source_updated_at=at, state="present", engine="api", scope="personal", first_seen_at=at, observed_at=at,
        changed_at=at, generation=1, verified_at=at)
    insert(
        "source_evidence_revisions", evidence_id=evidence, revision=1, version=version, fingerprint=fingerprint,
        state="present", status="open", source_updated_at=at, observed_at=at, verified_at=at, recorded_at=at, change="new")
    insert("source_evidence_versions", connection_id=connection, external_id=external_id, version=version, seen_at=at)
    insert(
        "capture_proposals", id=str(uuid.uuid4()), revision=1, kind="new_task", evidence_id=evidence, evidence_revision=1,
        state="pending", dedupe_key=dedupe_key, created_at=at, updated_at=at)

    # The proposal lane can exercise deferral and Settings without any
    # provider access. This account has no secret and no remaining tokens.
    [(owner,)] = store.execute("SELECT created_by FROM source_connections")
    key = str(uuid.uuid4())
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")
    audit = dict(created_by=owner, updated_by=owner, created_at=now, updated_at=now)
    insert("credential_eligibilities", id=key, revision=1, scope="general", principal_id=owner, **audit)
    insert("credential_endpoints", credential_id=key, endpoint="https://example.test")
    insert("credential_models", credential_id=key, model="example")
    insert(
        "credential_controls", credential_id=key, revision=1, generation=1, name="Synthetic review",
        provider="openai", priority=0, state="enabled", secret_ref=f"credential/{key}/{uuid.uuid4()}", **audit)
    insert(
        "credential_health", credential_id=key, revision=1, generation=1, state="unknown",
        consecutive_failures=0, backoff_attempt=0, updated_at=now)
    insert(
        "credential_budgets", credential_id=key, revision=1, window_seconds=86400, window_tokens=65536,
        max_in_flight=1, window_start=now, spent=65536, reserved=0, in_flight=0, updated_at=now)
# A checkpoint leaves the whole store in its database file.
store.execute("PRAGMA wal_checkpoint(TRUNCATE)")
store.close()
PY
	[[ ! -s $base/data/taskline.sqlite-wal ]] || die "the seeding script left a write-ahead log"
	mkdir -p "$dir"
	cp "$base/data/taskline.sqlite" "$dir/"
}

# Sets the system appearance: dark mode true or false. The first call keeps
# the appearance it replaces, which restore_appearance sets again.
set_dark_mode() {
	if [[ -z $saved_dark_mode ]]; then
		saved_dark_mode=$(osascript -e 'tell application "System Events" to tell appearance preferences to get dark mode') ||
			die "System Events did not report the appearance; allow the terminal to control it (Privacy & Security > Automation)"
	fi
	osascript -e "tell application \"System Events\" to tell appearance preferences to set dark mode to $1" >/dev/null ||
		die "System Events did not switch dark mode to $1"
}

restore_appearance() {
	[[ -n $saved_dark_mode ]] || return 0
	osascript -e "tell application \"System Events\" to tell appearance preferences to set dark mode to $saved_dark_mode" >/dev/null
	saved_dark_mode=
}

# The README screenshots (docs/screenshots, README.md). ScreenshotTests
# writes them to the UI scratch tree, once per appearance: the lane sets the
# system's light and then dark mode, since a window's materials draw what is
# behind it in the system's appearance, not the app's. The demo stores are
# seeded for every run. The test app's defaults are deleted before each run,
# so every window opens at its default size and place. The PNG files are then
# optimized without loss and each frame sequence becomes an animated PNG.
# The lane fails when an image is missing or the set is over the size
# budget of scripts/screenshots.py.
screenshots() {
	refuse_running_taskline
	need oxipng
	build_helper
	generate
	local dd=$derived/screenshots build_log=$results/screenshots-build.log base appearance language surface frames
	local app=$dd/Build/Products/Debug/Taskline.app shots=$root/docs/screenshots missing=()
	local leftover before
	leftover="${app#/private}/Contents/Helpers/taskline core serve-local"
	opened+=("${app#/private}/Contents/MacOS/Taskline( |$)" "$leftover")
	new_ui_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/run"
	for language in en ru; do
		seed_script "$base/seeds/demo-$language" demo "$language"
	done
	mkdir -p "$results"
	xcb TasklineUITests "$dd" "$build_log" -configuration Debug TASKLINE_BUNDLE_ID="$ui_app_id" build-for-testing
	check_warnings "$build_log"
	refuse_running_taskline
	before=$(pgrep -f "$leftover" || true)
	select_ascii_layout
	for appearance in light dark; do
		if [[ $appearance == dark ]]; then set_dark_mode true; else set_dark_mode false; fi
		defaults delete "$ui_app_id" >/dev/null 2>&1 || true
		rm -rf "$results/screenshots-$appearance.xcresult"
		TEST_RUNNER_TASKLINE_UI_SCRATCH=$base TEST_RUNNER_TASKLINE_UI_APP_ID=$ui_app_id \
			TEST_RUNNER_TASKLINE_SCREENSHOTS=$appearance \
			xcb TasklineUITests "$dd" "$results/screenshots-$appearance.log" -configuration Debug \
			TASKLINE_BUNDLE_ID="$ui_app_id" -resultBundlePath "$results/screenshots-$appearance.xcresult" \
			-only-testing:TasklineUITests/ScreenshotTests test-without-building
	done
	restore_layout
	restore_appearance
	check_leftovers "$leftover" "$before"
	for appearance in light dark; do
		for language in en ru; do
			for surface in main inspector menu settings capture; do
				[[ -f $base/screenshots/$surface-$language-$appearance.png ]] ||
					missing+=("$surface-$language-$appearance.png")
			done
		done
		[[ -d $base/screenshots/quick-capture-en-$appearance.frames ]] ||
			missing+=("quick-capture-en-$appearance.frames")
	done
	((${#missing[@]} == 0)) || die "ScreenshotTests did not write ${missing[*]}; see $results/screenshots-*.log"
	mkdir -p "$shots"
	find "$shots" -maxdepth 1 -name '*.png' -delete
	cp "$base"/screenshots/*.png "$shots/"
	oxipng --quiet --opt 4 --strip safe "$shots"/*.png
	for frames in "$base"/screenshots/*.frames; do
		frames=${frames##*/}
		python3 -I "$root/scripts/screenshots.py" apng "$base/screenshots/$frames" "$shots/${frames%.frames}.png"
	done
	python3 -I "$root/scripts/screenshots.py" budget "$shots"
	note "screenshots: $(find "$shots" -maxdepth 1 -name '*.png' | wc -l | tr -d ' ') images in docs/screenshots"
}

performance() {
	build_helper
	generate
	need footprint
	local dd=$derived/performance log=$results/performance-build.log out=$results/performance.txt
	local samples=$results/performance-samples.txt
	local bundle=$dd/Build/Products/Release/Taskline.app run base stream app_pid core_pid i size template
	xcb Taskline "$dd" "$log" -configuration Release TASKLINE_BUNDLE_ID="$ui_app_id" build
	check_warnings "$log"
	local app_bin="${bundle#/private}/Contents/MacOS/Taskline"
	local core_cmd="${bundle#/private}/Contents/Helpers/taskline core serve-local"
	if pgrep -f "$app_bin" >/dev/null; then
		die "this build of Taskline is running; quit it first"
	fi
	# open(1) starts the app outside this shell, and the app starts the
	# core, so a lane that fails or is interrupted stops both here.
	opened+=("$app_bin" "$core_cmd")
	seed_key
	{
		echo "host: $(sysctl -n hw.model), macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion)), $(sysctl -n hw.ncpu) CPUs"
		echo "load average at start: $(sysctl -n vm.loadavg | awk '{ print $2, $3, $4 }')"
		echo "build: Release, $ui_app_id"
		echo "fixture: $seed_fixture"
	} >"$out"
	: >"$samples"
	for size in "${perf_sizes[@]}"; do
		template=
		if [[ $size -ne 0 ]]; then
			seed_template "$size"
			template=$template_dir
		fi
		for ((run = 1; run <= perf_runs; run++)); do
			new_scratch
			base=$scratch_dir
			mkdir -m 0700 "$base/data" "$base/data/app" "$base/run"
			if [[ -n $template ]]; then
				cp "$template/taskline.sqlite" "$base/data/"
				chmod 0600 "$base/data/taskline.sqlite"
			fi
			printf '%s' '{"version":1,"welcomeShown":true,"drafts":{},"outbox":[]}' >"$base/data/app/state.json"
			chmod 0600 "$base/data/app/state.json"
			log stream --style compact --level info --predicate "$(metrics_predicate "$bundle")" \
				>"$base/metrics.log" 2>/dev/null &
			stream=$!
			background+=("$stream")
			sleep 2
			open -g -n --env "TASKLINE_DATA_DIR=$base/data" --env "TASKLINE_RUNTIME_DIR=$base/run" "$bundle" \
				--args -ApplePersistenceIgnoreState YES
			for ((i = 0; i < 1200; i++)); do
				grep -q 'cold-start list' "$base/metrics.log" && break
				sleep 0.1
			done
			grep -q 'cold-start list' "$base/metrics.log" || {
				stop_background "$stream"
				pkill -TERM -f "$app_bin" || true
				pkill -TERM -f "$core_cmd" || true
				die "$size tasks, run $run: no cold-start line within 120 s"
			}
			sed -nE "s/.*cold-start (window|list) ms=([0-9.]+).*/tasks $size run $run cold-start \1 \2 ms/p" \
				"$base/metrics.log" >>"$samples"
			app_pid=$(first_pid "$app_bin")
			[[ -n $app_pid ]] || die "$size tasks, run $run: the app is not running after its cold start"
			core_pid=$(first_pid "$core_cmd")
			[[ -n $core_pid ]] || die "$size tasks, run $run: the app's core is not running after its cold start"
			if [[ $run -eq $perf_runs ]]; then
				# Idle: no surface visible to poll for, the window behind the
				# front app. Settle first, then count processor time.
				sleep 10
				local app0 core0 app1 core1
				app0=$(cpu_seconds "$app_pid")
				core0=$(cpu_seconds "$core_pid")
				sleep "$perf_idle"
				app1=$(cpu_seconds "$app_pid")
				core1=$(cpu_seconds "$core_pid")
				{
					awk -v n="$size" -v a="$app1" -v b="$app0" -v t="$perf_idle" \
						'BEGIN { printf "tasks %s idle %d s: cpu app %.2f %%\n", n, t, (a - b) / t * 100 }'
					awk -v n="$size" -v a="$core1" -v b="$core0" -v t="$perf_idle" \
						'BEGIN { printf "tasks %s idle %d s: cpu core %.2f %%\n", n, t, (a - b) / t * 100 }'
					echo "tasks $size idle footprint app $(footprint_mb "$app_pid") MB"
					echo "tasks $size idle footprint core $(footprint_mb "$core_pid") MB"
				} >>"$samples"
			fi
			stop_background "$stream"
			kill -TERM "$app_pid" 2>/dev/null || true
			for ((i = 0; i < 100; i++)); do
				pgrep -f "$app_bin" >/dev/null || break
				sleep 0.1
			done
			# The app is gone without its Quit, so the core it started is
			# stopped here.
			pkill -TERM -f "$core_cmd" || true
			for ((i = 0; i < 100; i++)); do
				pgrep -f "$core_cmd" >/dev/null || break
				sleep 0.1
			done
			if pgrep -f "$app_bin" >/dev/null || pgrep -f "$core_cmd" >/dev/null; then
				pkill -KILL -f "$app_bin" || true
				pkill -KILL -f "$core_cmd" || true
				die "$size tasks, run $run: the app or its core did not stop"
			fi
		done
	done
	cat "$samples" >>"$out"
	local event
	for size in "${perf_sizes[@]}"; do
		for event in window list; do
			awk -v n="$size" -v e="$event" '$2 == n && $5 == "cold-start" && $6 == e { print $7 }' "$samples" |
				sort -n | awk -v n="$size" -v e="$event" '{ v[NR] = $1 } END {
					if (NR == 0) exit 1
					m = (NR % 2) ? v[(NR + 1) / 2] : (v[NR / 2] + v[NR / 2 + 1]) / 2
					printf "tasks %s cold-start %s median %.1f ms, max %.1f ms (%d runs)\n", n, e, m, v[NR], NR }' >>"$out" ||
				die "no cold-start $event lines for $size tasks in $samples"
		done
	done
	sed 's/^/    /' "$out"
}

repro_sha=
helper_repro() {
	need go
	local tmp sum
	new_scratch
	tmp=$scratch_dir
	build_helper
	for n in 1 2; do
		mkdir "$tmp/cache$n"
		GOCACHE=$tmp/cache$n CGO_ENABLED=1 go build -trimpath -o "$tmp/taskline$n" ./cmd/taskline
	done
	sum=$(shasum -a 256 "$helper" | cut -d' ' -f1)
	repro_sha=$sum
	note "helper sha256:$sum"
	for n in 1 2; do
		[[ $(shasum -a 256 "$tmp/taskline$n" | cut -d' ' -f1) == "$sum" ]] ||
			die "a build from an empty cache differs from $helper"
	done
}

app_bundle=
app() {
	build_helper
	generate
	local dd=$derived/release log=$results/app.log
	xcb Taskline "$dd" "$log" -configuration Release build
	app_bundle=$dd/Build/Products/Release/Taskline.app
	codesign --verify --deep --strict "$app_bundle"
	codesign --verify --strict "$app_bundle/Contents/Helpers/taskline"
	codesign --verify --strict "$app_bundle/Contents/PlugIns/TasklineShare.appex"
	# What signed it, without the certificate's name, which names a person.
	if codesign -dv "$app_bundle" 2>&1 | grep -q '^Signature=adhoc'; then
		note "signed ad hoc (no DEVELOPMENT_TEAM in apps/macos/Config/Local.xcconfig)"
	else
		note "signed with the Apple Development identity of the team in apps/macos/Config/Local.xcconfig"
	fi
	echo "$app_bundle"
}

# A Debug build is another app to the system (com.stokaro.taskline.dev)
# and, unless TASKLINE_DATA_DIR names a store, opens the development store
# (AppModel), however it is started. A Release build is the real app and
# opens the real store, so run never makes one; app does.
run() {
	build_helper
	generate
	local dd=$derived/run log=$results/run.log bundle data env=()
	xcb Taskline "$dd" "$log" -configuration Debug build
	bundle=$dd/Build/Products/Debug/Taskline.app
	data=${TASKLINE_DATA_DIR:-$HOME/Library/Application Support/Taskline Dev}
	if [[ -n ${TASKLINE_DATA_DIR:-} ]]; then
		mkdir -p "$data"
		chmod 0700 "$data"
		env+=(--env "TASKLINE_DATA_DIR=$data")
	fi
	[[ -z ${TASKLINE_RUNTIME_DIR:-} ]] || env+=(--env "TASKLINE_RUNTIME_DIR=$TASKLINE_RUNTIME_DIR")
	# open passes the environment only to a new process.
	if pgrep -f "${bundle#/private}/Contents/MacOS/Taskline" >/dev/null; then
		die "this build of Taskline is running; quit it first"
	fi
	note "store: $data"
	open ${env[@]+"${env[@]}"} "$bundle"
}

# The oldest macOS the app supports (MACOSX_DEPLOYMENT_TARGET) has no Xcode
# of .xcode-version, so CI builds there with that Xcode and runs the result
# on the older system without building. The products keep the .xctestrun
# file next to Debug/, as xcodebuild writes it, and the second helper the
# upgrade tests install.
#
# The test bundle uses Swift Testing of the Xcode that built it, and the
# older Xcode's Testing.framework lacks symbols it needs, so the build's
# Testing.framework, its cross-import overlays such as _Testing_Foundation
# (loaded at run time, and the older ones need the older Testing) and its
# lib_TestingInterop.dylib travel in Debug/, which the .xctestrun puts first
# on the test process's framework and library paths. All support macOS 14
# and later. The test runner and XCTest stay the older Xcode's.
min_os_build() {
	build_helper
	build_helper_next
	generate
	local dd=$derived/min-os log=$results/min-os-build.log developer shared testing interop overlay
	developer=${DEVELOPER_DIR:-$(xcode-select -p)}
	shared=$developer/../SharedFrameworks
	testing=$shared/Testing.framework
	interop=$developer/Platforms/MacOSX.platform/Developer/usr/lib/lib_TestingInterop.dylib
	[[ -d $testing && -f $interop ]] || die "no Testing.framework or lib_TestingInterop.dylib in $developer"
	rm -rf "$dd" "$min_os_dir"
	# Without the preview dylib, as the unit lanes build the app.
	xcb Taskline "$dd" "$log" -configuration Debug ENABLE_DEBUG_DYLIB=NO build-for-testing
	check_warnings "$log"
	mkdir -p "$min_os_dir"
	cp -R "$dd/Build/Products/." "$min_os_dir/"
	cp "$helper_next" "$min_os_dir/taskline-next"
	cp -R "$testing" "$min_os_dir/Debug/"
	for overlay in "$shared"/_Testing_*.framework; do
		[[ ! -d $overlay ]] || cp -R "$overlay" "$min_os_dir/Debug/"
	done
	cp "$interop" "$min_os_dir/Debug/"
	# The run on the oldest macOS must run every test these products hold,
	# so their number travels with them.
	local runs=("$min_os_dir"/*.xctestrun) listing=$results/min-os-tests.json
	[[ -f ${runs[0]} && ${#runs[@]} -eq 1 ]] || die "expected one .xctestrun in $min_os_dir"
	xcodebuild test-without-building -xctestrun "${runs[0]}" -destination "$destination" -enumerate-tests \
		-test-enumeration-style flat -test-enumeration-format json -test-enumeration-output-path "$listing" \
		>"$results/min-os-enumerate.log" 2>&1 || die "could not list the tests; see $results/min-os-enumerate.log"
	python3 -I -c '
import json, sys
def count(node):
    if isinstance(node, dict):
        return sum(len(v) if k == "enabledTests" else count(v) for k, v in node.items())
    if isinstance(node, list):
        return sum(count(v) for v in node)
    return 0
print(count(json.load(open(sys.argv[1]))))
' "$listing" >"$min_os_dir/test-count" || die "could not read the test listing $listing"
	[[ $(<"$min_os_dir/test-count") =~ ^[1-9][0-9]*$ ]] || die "the products hold no test ($listing)"
	note "products: $min_os_dir, with Swift Testing from $developer and $(<"$min_os_dir/test-count") tests"
}

min_os_test() {
	local runs=("$min_os_dir"/*.xctestrun) log=$results/min-os-unit.log bundle=$results/min-os-unit.xcresult
	local app=$min_os_dir/Debug/Taskline.app rc=0 run base stream i app_pid core_pid
	local bundled=$app/Contents/Helpers/taskline
	local app_bin="${app#/private}/Contents/MacOS/Taskline" core_cmd="${bundled#/private} core serve-local"
	[[ -f ${runs[0]} && ${#runs[@]} -eq 1 ]] || die "expected one .xctestrun in $min_os_dir; run min-os-build first"
	[[ -x $bundled && -x $min_os_dir/taskline-next ]] || die "the helpers are missing from $min_os_dir"
	[[ -f $min_os_dir/test-count ]] || die "$min_os_dir has no test count; run min-os-build first"
	note "macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion)), $(xcodebuild -version | tr '\n' ' ')"
	new_scratch
	run=$scratch_dir
	mkdir -m 0700 "$run/data" "$run/run"
	rm -rf "$bundle"
	mkdir -p "$results"
	# The same environment as the unit lanes, with the helper the products'
	# app bundles.
	TASKLINE_DATA_DIR=$run/data TASKLINE_RUNTIME_DIR=$run/run \
		TEST_RUNNER_TASKLINE_DATA_DIR=$run/data TEST_RUNNER_TASKLINE_RUNTIME_DIR=$run/run \
		TEST_RUNNER_TASKLINE_TEST_HELPER=$bundled TEST_RUNNER_TASKLINE_TEST_HELPER_NEXT=$min_os_dir/taskline-next \
		TEST_RUNNER_TASKLINE_REQUIRE_HELPER=1 \
		xcodebuild test-without-building -xctestrun "${runs[0]}" -destination "$destination" \
		-resultBundlePath "$bundle" >"$log" 2>&1 || rc=$?
	grep -E '(error|warning): |^\s*✘|Test run with|\*\* [A-Z -]+ \*\*' "$log" | awk '!seen[$0]++' | head -100 || true
	note "log: $log"
	((rc == 0)) || die "the unit tests failed on macOS $(sw_vers -productVersion) (exit $rc)"
	count_passed "$log"
	[[ $passed_tests == "$(<"$min_os_dir/test-count")" ]] ||
		die "$passed_tests tests passed on macOS $(sw_vers -productVersion), and the products hold $(<"$min_os_dir/test-count")"
	note "$passed_tests tests passed, as many as the products hold"
	if grep -E '^[^ ]* Test .* skipped' "$log"; then
		die "tests were skipped"
	fi

	# Launch: the app opens its window behind the front app, shows the list
	# from its core, and quits on SIGTERM.
	if pgrep -f "$app_bin" >/dev/null; then
		die "this build of Taskline is running; quit it first"
	fi
	opened+=("$app_bin( |$)" "$core_cmd")
	new_scratch
	base=$scratch_dir
	mkdir -m 0700 "$base/data" "$base/data/app" "$base/run"
	printf '%s' '{"version":1,"welcomeShown":true,"drafts":{},"outbox":[]}' >"$base/data/app/state.json"
	chmod 0600 "$base/data/app/state.json"
	log stream --style compact --level info --predicate "$(metrics_predicate "$app")" >"$base/metrics.log" 2>/dev/null &
	stream=$!
	background+=("$stream")
	sleep 2
	open -g -n --env "TASKLINE_DATA_DIR=$base/data" --env "TASKLINE_RUNTIME_DIR=$base/run" "$app" \
		--args -ApplePersistenceIgnoreState YES
	for ((i = 0; i < 1200; i++)); do
		grep -q 'cold-start list' "$base/metrics.log" && break
		sleep 0.1
	done
	grep -q 'cold-start list' "$base/metrics.log" || die "launch: no list within 120 s on macOS $(sw_vers -productVersion)"
	note "launch: $(sed -nE 's/.*(cold-start (window|list) ms=[0-9.]+).*/\1/p' "$base/metrics.log" | tr '\n' ' ')"
	app_pid=$(first_pid "$app_bin")
	[[ -n $app_pid ]] || die "launch: the app is not running after its list appeared"
	core_pid=$(first_pid "$core_cmd")
	[[ -n $core_pid ]] || die "launch: the app's core is not running after its list appeared"
	kill -TERM "$app_pid"
	for ((i = 0; i < 100; i++)); do
		kill -0 "$app_pid" 2>/dev/null || break
		sleep 0.2
	done
	! kill -0 "$app_pid" 2>/dev/null || die "launch: the app did not quit within 20 s of SIGTERM"
	stop_background "$stream"
	note "launch: the list and the core came up, and the app quit"
}

case ${1:-} in
helper) build_helper ;;
generate) generate ;;
build) build ;;
lint) lint ;;
strings) strings_check ;;
unit-tsan) unit tsan -enableThreadSanitizer libclang_rt.tsan_osx_dynamic.dylib ;;
unit-asan) unit asan -enableAddressSanitizer libclang_rt.asan_osx_dynamic.dylib ;;
notifications) notifications ;;
notifications-setup) notifications_setup ;;
performance) performance ;;
ui) ui ;;
screenshots) screenshots ;;
helper-repro) helper_repro ;;
verify-release)
	helper_repro
	app
	[[ $(shasum -a 256 "$helper" | cut -d' ' -f1) == "$repro_sha" ]] ||
		die "Release helper input differs from the clean builds"
	python3 -I scripts/verify-source-build.py "$app_bundle" "$repro_sha" "$results/source-build.json"
	;;
app) app ;;
run) run ;;
min-os-build) min_os_build ;;
min-os-test) min_os_test ;;
*)
	sed -n '6,45p' "$0" >&2
	exit 2
	;;
esac
