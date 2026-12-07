# Recipe of the home box: a full shell base for working on the files
# of the workspace. It runs as root in a fresh instance, after the base
# setup that every box gets. The box is offline; it is put
# online only while this recipe runs.

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates \
    coreutils findutils rsync file tree less \
    python3 jq ripgrep \
    zip unzip xz-utils zstd p7zip-full

apt-get clean
