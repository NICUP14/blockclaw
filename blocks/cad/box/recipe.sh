# Recipe of the cad box. It runs as root in a fresh instance, after
# the base setup that every box gets.
#
# Open CAD Studio is a desktop application: its MCP endpoint exposes the
# live editor. So it gets a virtual display, with software rendering since
# the instance has no graphics card.

readonly OCS_VERSION=v2026.48
readonly OCS_SHA256=664e27bd8ba2d47269b5a3bcc824de4d8318d91afb679a963e06ab8a3e001db1
readonly OCS_URL="https://github.com/HakanSeven12/OpenCADStudio/releases/download/${OCS_VERSION}/OpenCADStudio-${OCS_VERSION}-linux-x86_64.AppImage"
readonly INSTALL_DIR=/opt/opencadstudio
readonly DISPLAY_NUMBER=:99

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates curl \
    xvfb libgl1-mesa-dri mesa-vulkan-drivers libvulkan1 libegl1 \
    libxkbcommon0 libxkbcommon-x11-0 libx11-6 libx11-xcb1 libxcursor1 libxi6 libxrandr2 \
    libwayland-client0 libfontconfig1 fonts-dejavu-core fonts-liberation

# The release is pinned by version and checksum. An AppImage normally
# mounts itself with FUSE, which a container does not have, so it is
# unpacked instead.
workdir=$(mktemp --directory)
curl --fail --silent --show-error --location --output "${workdir}/OpenCADStudio.AppImage" "${OCS_URL}"
echo "${OCS_SHA256}  ${workdir}/OpenCADStudio.AppImage" | sha256sum --check --quiet
chmod +x "${workdir}/OpenCADStudio.AppImage"
(cd "${workdir}" && ./OpenCADStudio.AppImage --appimage-extract >/dev/null)
rm --recursive --force "${INSTALL_DIR}"
mv "${workdir}/squashfs-root" "${INSTALL_DIR}"
rm --recursive --force "${workdir}"
# The unpacked tree is readable by root only; the application runs as the
# workspace's user.
chmod --recursive a+rX "${INSTALL_DIR}"

# The launcher puts the application on the virtual display.
cat >/usr/local/bin/OpenCADStudio <<LAUNCHER
#!/bin/sh
export DISPLAY=${DISPLAY_NUMBER}
exec ${INSTALL_DIR}/AppRun "\$@"
LAUNCHER
chmod +x /usr/local/bin/OpenCADStudio

# Each service restarts forever, two seconds apart: without
# StartLimitIntervalSec=0 systemd gives up after five quick failures, and
# nothing in the instance would start it again.
cat >/etc/systemd/system/xvfb.service <<UNIT
[Unit]
Description=Virtual display for Open CAD Studio
StartLimitIntervalSec=0

[Service]
User=${CLAW_UID}
ExecStart=/usr/bin/Xvfb ${DISPLAY_NUMBER} -screen 0 1600x1000x24 -nolisten tcp
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now xvfb.service

apt-get clean
