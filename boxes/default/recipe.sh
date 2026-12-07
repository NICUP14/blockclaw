# Recipe of the default box: a minimal shell base for the shell tool
# and for skill scripts. It runs as root in a fresh instance, after the
# base setup that every box gets. Tools for one kind of work belong
# to that kind's box; a task that needs a compiler or anything else
# installs it.

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates curl wget git \
    python3 python3-venv python3-pip pipx \
    nodejs npm \
    jq ripgrep file tree less \
    zip unzip xz-utils zstd p7zip-full

apt-get clean
