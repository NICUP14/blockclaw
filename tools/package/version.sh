#!/usr/bin/env bash
# version.sh: prints the packages' version for this tree (Makefile, package).
#
#   v0.1.0 on this commit        0.1.0
#   3 commits after v0.1.0       0.1.0+3.gabc1234
#   no v*.*.* tag                0.0.0+gabc1234
#   uncommitted changes          .dirty at the end
#
# No hyphen: neither dpkg nor pacman allow one in a version.
set -euo pipefail
if described=$(git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --dirty=.dirty 2>/dev/null); then
	described=${described#v}
	# 0.1.0-3-gabc1234[.dirty] -> 0.1.0+3.gabc1234[.dirty]
	if [[ $described =~ ^([0-9]+\.[0-9]+\.[0-9]+)-([0-9]+)-(g[0-9a-f]+)(.*)$ ]]; then
		described="${BASH_REMATCH[1]}+${BASH_REMATCH[2]}.${BASH_REMATCH[3]}${BASH_REMATCH[4]}"
	fi
	echo "$described"
else
	echo "0.0.0+g$(git rev-parse --short HEAD)$(git diff --quiet HEAD 2>/dev/null || echo .dirty)"
fi
