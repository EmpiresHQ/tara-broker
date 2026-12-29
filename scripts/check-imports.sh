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
# set -f, and not only for tidiness: the allowed lists below are unquoted on
# purpose so that each entry reaches the case matcher as a word, and an entry
# like services/* is a pattern, not a file name. Without set -f the shell
# replaces it with the directories that happen to exist, and a catalog that
# imports a nested portal such as services/health/providers/x is refused for no
# reason. Word splitting stays on: this disables pathname expansion only.
set -f

cd "$(dirname "$0")/.." || exit 1

MODULE='github.com/EmpiresHQ/tara-broker'

# A module import path as it appears in a file, with its opening quote or
# backtick and without the closing one.
IMPORT_RE='["`]'"$MODULE"'/[^"`[:space:]]*'

# What contracts section 1 lets *test* files import on top of their own row,
# everywhere. authn and its test helper join it from E18: provider and core
# tests run against them, and the fake-only guard below keeps authn/authntest
# out of production files. writecheck is the write-checking harness of section 7:
# a portal test needs it whether the portal sits at the top of services/ or nests
# under another one, and the same rule cannot name every depth.
TEST_EXCEPTIONS='tara/taratest testutil/fakeportal testutil/writecheck testutil/storetest store service authn authn/authntest'

# The extra imports of section 1 that belong only to *core and edge
# integration tests* - the existing fixture portals and the one provider the
# login chain walks. Outside those directories, and in every portal package
# whose own row does not name them, a test file importing a sibling portal is
# still an error.
INTEGRATION_EXCEPTIONS='providers/govsso services/health services/fines services/eesti'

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
		allowed=$*
		# The one per-file row of the table: catalog/providers_gen.go is
		# generated and alone imports the portal leaves (contracts section 1).
		[ "$f" = "catalog/providers_gen.go" ] && allowed="service services/*"
		for p in $(module_imports "$f"); do
			ok=0
			for a in $allowed; do
				case $p in
				$a) ok=1 ;;
				esac
			done
			[ "$ok" -eq 1 ] || complain "$f: $dir/ may not import $p"
		done
	done
}

# row DIR ALLOWED...: one row of the table, applied to the non-test files of
# DIR with the row's own permissions and to its test files with the test
# exceptions added; the core and edge directories add the integration
# exceptions, which let their end-to-end tests import the fixture portals and
# the login-chain provider.
row() {
	dir=$1
	shift
	may_import "$dir" src "$@"
	exc=$TEST_EXCEPTIONS
	case $dir in
	tara|router|dashboard|daemon|cmd/tara-brokerd)
		exc="$exc $INTEGRATION_EXCEPTIONS" ;;
	esac
	may_import "$dir" test "$@" $exc
}

# row_re DIR ALLOWED...: the recursive form of row, for the rows the table
# writes with a trailing /** (providers/** and services/**). Every package
# directory at or below DIR obeys the same row, because a portal may nest
# inside another portal and an authentication provider may grow one too.
# Only a directory named testdata is left out - that is where the go tool keeps
# fixtures, and a production package with a similar name (testdataapi) is a
# package like any other.
row_re() {
	dir=$1
	shift
	for d in $(find "$dir" -type d -name testdata -prune -o -type d -print 2>/dev/null | sort); do
		row "$d" "$@"
	done
}

# The rows of the table in contracts section 1, one line each.
row store                    # may import no package of this module
row authn                    # may import no package of this module
row authn/authntest          authn
# providers/**: one independent package per authentication provider, nested
# packages included.
row_re providers             authn
row tara                     store authn internal/loginqr
row tara/taratest            tara service authn store testutil/fakeportal testutil/storetest
row service                  tara authn
# services/**: one reviewed Go package per portal, and a portal may nest inside
# another one (services/health/providers/x). E18-T5 discovers those leaves, so
# the row is applied at every depth instead of naming the portals that exist
# today.
row_re services              tara service authn providers/govsso providers/direct providers/dokobit
row catalog                  service
row internal/portalgen       # may import no package of this module
row internal/loginqr         # may import no package of this module
row internal/liveqr          tara authn store
row update                   tara
row router                   tara service store authn internal/loginqr internal/liveqr
row dashboard                tara store service authn internal/loginqr internal/liveqr
# The daemon runs on the generated catalog: no production file of it imports a
# concrete portal package any more (contracts section 1). Test files keep the
# integration exception, so they can still build a portal over the fake.
row daemon                   tara service store router dashboard update catalog authn internal/liveqr
row cmd/tara-brokerd         daemon store dashboard tara agents update authn internal/loginqr
row cmd/tara-cardsign        # may import no package of this module
row testutil/fakeportal      # may import no package of this module
row testutil/writecheck        router service tara store   # test harness only
row testutil/storetest         store
row skills                   # may import no package of this module
row agents                   skills

# No file outside mvp/, tests included, imports the old code.
for f in $(go_files . all); do
	case $f in
	mvp/*) ;;
	*) grep -qF -- 'tara-broker/mvp/' "$f" && complain "$f: imports the old code under mvp/" ;;
	esac
done

# A fake is for tests only: no non-test file outside fakeportal/taratest
# imports one, whatever the row says. Contracts section 1 lets the taratest
# package itself use testutil/fakeportal; no other production file may, and
# authn/authntest stays out of production entirely.
for f in $(go_files . src); do
	case $f in
	tara/taratest/*) ;;
	*) module_imports "$f" | grep -qx 'tara/taratest' &&
		complain "$f: a non-test file outside tara/taratest/ may not import tara/taratest" ;;
	esac
	case $f in
	testutil/*|tara/taratest/*) ;;
	*) module_imports "$f" | grep -qx 'testutil/fakeportal' &&
		complain "$f: a non-test file outside testutil/ and tara/taratest/ may not import testutil/fakeportal" ;;
	esac
	case $f in
	authn/authntest/*) ;;
	*) module_imports "$f" | grep -qx 'authn/authntest' &&
		complain "$f: a non-test file outside authn/authntest/ may not import authn/authntest" ;;
	esac
	case $f in
	testutil/writecheck/*) ;;
	*) module_imports "$f" | grep -qx 'testutil/writecheck' &&
		complain "$f: a non-test file may not import testutil/writecheck" ;;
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

# Section 1 also restricts provider and portal source to a reviewed standard-
# library subset and forbids unsafe constructs; the generator's AST lint
# enforces that, when this tree carries the generator. The fixture trees the
# generator tests build do not.
if [ -f internal/portalgen/lint.go ]; then
	out=$(GOPROXY=off go run ./internal/portalgen lint 2>&1) || {
		printf '%s\n' "$out"
		status=1
	}
fi

[ "$status" -eq 0 ] && printf 'check-imports: ok\n'
exit "$status"
