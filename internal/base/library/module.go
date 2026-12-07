package library

import (
	"path/filepath"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
)

// Name is the module's name in the catalog and in config.yaml.
const Name = "library"

// Module plugs the library into the kernel.
var Module = contract.Module{Name: Name, Open: open, Guide: guide}

// open opens the library in the module's folder of the workspace, where the
// agent and the owner can see the documents, with its record (library.db)
// and the documents waiting to be put back in the private folder. The
// record holds what undoing a removal needs, so it is never deleted to be
// rebuilt.
func open(host contract.Host) (contract.Builtin, error) {
	config := settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger())
	return openWith(host.Home(), host.Workspace(), host.Dir(), config)
}
