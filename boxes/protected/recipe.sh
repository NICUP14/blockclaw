# Recipe of the protected box: a minimal base. It runs as root in a
# fresh instance, after the base setup that every box gets. Each
# server comes with its own step in recipe.d/, which runs after this one
# and installs what that server needs, pinned.

apt-get update
apt-get install --yes --no-install-recommends ca-certificates

apt-get clean
