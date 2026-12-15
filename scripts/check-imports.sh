#!/bin/sh
# check-imports.sh keeps the package table of docs/plan/contracts.md section 1
# and the time rule of section 2 honest. It prints every file that breaks a
# rule and exits non-zero if there was one.
#
# The table is read the other way round: in a file of a row, *every* import of
# this module must be one of the paths that row allows; anything else, known or
# not, fails.
#
# Run it from anywhere: it works from the repository root it lives in.
set -u

cd "$(dirname "$0")/.." || exit 1

MODULE='github.com/EmpiresHQ/tara-broker'

# A module import path as it appears in a file, with its opening quote or
# backtick and without the closing one.
IMPORT_RE='["`]'"$MODULE"'/[^"`[:space:]]*'

# What contracts section 1 lets *test* files import on top of their own row.
TEST_EXCEPTIONS='tara/taratest testutil/fakeportal store service services/health services/fines services/eesti'

status=0

complain() {
	printf '%s\n' "$*"
	status=1
}

# go_files DIR KIND [1]: the Go files under DIR, KIND is src (non-test), test
# or all. With a third argument the search stops at DIR itself: a row of the
# table is about the files directly in that directory, not those of a
# subpackage such as tara/taratest under tara/.
go_files() {
	dir=$1
	kind=$2
	depth=
	[ "${3:-}" = 1 ] && depth='-maxdepth 1'
	# $depth is either empty or the two words assigned above, so it is
	# deliberately unquoted. find wants the path before its expressions.
	case $kind in
	test) find "$dir" $depth -type f -name '*_test.go' 2>/dev/null ;;
	all) find "$dir" $depth -type f -name '*.go' 2>/dev/null ;;
	*) find "$dir" $depth -type f -name '*.go' ! -name '*_test.go' 2>/dev/null ;;
	esac | sed 's|^\./||'
}

# module_imports FILE: every import of this module that FILE mentions, one per
# line, as a path relative to the module root (store, tara/taratest, ...).
# The opening quote or backtick before the module path is required, so a URL
# inside a longer string is not an import.
module_imports() {
	grep -oE -- "$IMPORT_RE" "$1" 2>/dev/null |
		sed 's|^["`]||' |
		sed "s|^$MODULE/||"
}

# may_import DIR KIND ALLOWED...: fail on every import of this module, in the
# files of that kind directly in DIR, that is not one of ALLOWED.
may_import() {
	dir=$1
	kind=$2
	shift 2
	list=$(go_files "$dir" "$kind" 1)
	[ -n "$list" ] || return 0
	for f in $(grep -lE -- "$IMPORT_RE" $list); do
		for p in $(module_imports "$f"); do
			ok=0
			for a in "$@"; do
				[ "$a" = "$p" ] && ok=1
			done
			[ "$ok" -eq 1 ] || complain "$f: $dir/ may not import $p"
		done
	done
}

# row DIR ALLOWED...: one row of the table, applied to the non-test files of
# DIR with the row's own permissions and to its test files with the test
# exceptions added.
row() {
	dir=$1
	shift
	may_import "$dir" src "$@"
	may_import "$dir" test "$@" $TEST_EXCEPTIONS
}

# The rows of the table in contracts section 1, one line each.
row store                    # may import no package of this module
row tara                   store
row tara/taratest          tara service
row service                tara
row services/health        tara service
row services/fines         tara service
row services/eesti         tara service
row update                 tara
row router                 tara service store
row dashboard              tara store service
row daemon                 tara service store services/health services/fines services/eesti router dashboard update
row cmd/tara-brokerd       daemon store dashboard tara agents update
row testutil/fakeportal    # may import no package of this module
row skills                 # may import no package of this module
row agents                 skills

# No file outside mvp/, tests included, imports the old code.
for f in $(go_files . all); do
	case $f in
	mvp/*) ;;
	*) grep -qF -- 'tara-broker/mvp/' "$f" && complain "$f: imports the old code under mvp/" ;;
	esac
done

# A fake is for tests only: no non-test file outside fakeportal/taratest
# imports one, whatever the row says.
for f in $(go_files . src); do
	case $f in
	tara/taratest/*) ;;
	*) module_imports "$f" | grep -qx 'tara/taratest' &&
		complain "$f: a non-test file outside tara/taratest/ may not import tara/taratest" ;;
	esac
	case $f in
	testutil/*) ;;
	*) module_imports "$f" | grep -qx 'testutil/fakeportal' &&
		complain "$f: a non-test file outside testutil/ may not import testutil/fakeportal" ;;
	esac
done

# Section 2: only the clock and the two test helpers may read real time or
# wait on it. Everything else takes a tara.Clock.
for f in $(go_files . src); do
	case $f in
	mvp/*|testutil/*|tara/taratest/*|tara/clock.go) continue ;;
	esac
	grep -qE 'time\.(Now|Sleep|After|NewTimer|Tick)\(' "$f" &&
		complain "$f: calls a real-time function; take a tara.Clock instead"
done

[ "$status" -eq 0 ] && printf 'check-imports: ok\n'
exit "$status"
