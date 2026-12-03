// Command csi-winsrv-iscsi runs the controller or the node plugin of the CSI driver.
package main

import (
	"context"
	"os"

	"github.com/bear-san/csi-winsrv-iscsi/internal/csiapp"
)

func main() {
	os.Exit(csiapp.Main(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
