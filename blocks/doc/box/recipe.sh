# Recipe of the doc box. It runs as root in a fresh instance, after
# the base setup that every box gets.
#
# PdfCraft's command-line tool does the PDF work; pandoc and poppler
# convert between formats, which is also how library documents become
# markdown. ONLYOFFICE Document Builder creates and edits Word, Excel and
# PowerPoint files from a builder script.

readonly PDFCRAFT_VERSION=0.22.0
readonly PDFCRAFT_SHA256=a7e0e781e55adc633b68b417ec9860115ccaa2cc636588f183ae03e66a5edcdb
readonly PDFCRAFT_URL="https://github.com/storytold/pdfcraft/releases/download/v${PDFCRAFT_VERSION}/pdfcraft-${PDFCRAFT_VERSION}-linux-x86_64.deb"

# Document Builder 8.2.0 is the last release that saves documents as they
# are: from 8.3 on, a copy without a commercial licence stamps
# "Unregistered Version" on every page. This is the .deb of its GitHub
# release; the same file, with this SHA-256, is in ONLYOFFICE's apt
# repository (download.onlyoffice.com/repo/debian, Packages index). To move
# the pin: change both lines, and first check that a document made with
# the new version carries no watermark.
readonly DOCBUILDER_VERSION=8.2.0
readonly DOCBUILDER_SHA256=5dd570200cb72db9f59a4e31dc7ad8af5d2de979c194f45f4fc2a7785cf67d70
readonly DOCBUILDER_URL="https://github.com/ONLYOFFICE/DocumentBuilder/releases/download/v${DOCBUILDER_VERSION}/onlyoffice-documentbuilder_amd64.deb"

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates curl \
    pandoc poppler-utils qpdf ghostscript \
    tesseract-ocr tesseract-ocr-eng ocrmypdf \
    fonts-dejavu-core fonts-liberation

# The release is pinned by version and checksum. The package installs
# /usr/bin/pdfcraft-cli.
workdir=$(mktemp --directory)
curl --fail --silent --show-error --location --output "${workdir}/pdfcraft.deb" "${PDFCRAFT_URL}"
echo "${PDFCRAFT_SHA256}  ${workdir}/pdfcraft.deb" | sha256sum --check --quiet
apt-get install --yes --no-install-recommends "${workdir}/pdfcraft.deb"
rm --recursive --force "${workdir}"

pdfcraft-cli --help >/dev/null

# Document Builder: the package installs /opt/onlyoffice/documentbuilder,
# and takes its few libraries and fonts from Debian. Its own launchers
# pass their arguments unquoted, so the tool is src/docbuilder.
workdir=$(mktemp --directory)
curl --fail --silent --show-error --location --output "${workdir}/documentbuilder.deb" "${DOCBUILDER_URL}"
echo "${DOCBUILDER_SHA256}  ${workdir}/documentbuilder.deb" | sha256sum --check --quiet
apt-get install --yes --no-install-recommends "${workdir}/documentbuilder.deb"
install --mode 755 "${CLAW_SRC}/docbuilder" /usr/local/bin/docbuilder

# The first run lists the fonts into the program's folder, which is root's
# and read-only to the agent's user, so it runs here, once. It is also the
# proof that the program works.
printf 'builder.CreateFile("docx");\nbuilder.SaveFile("docx", "check.docx");\nbuilder.CloseFile();\n' \
    | (cd "${workdir}" && docbuilder)
test -s "${workdir}/check.docx"
test -s /opt/onlyoffice/documentbuilder/sdkjs/common/AllFonts.js
rm --recursive --force "${workdir}"

apt-get clean
