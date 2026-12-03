// Command csi-winsrv-iscsi-agent provisions iSCSI targets on Windows Server for the CSI controller.
package main

import (
	"context"
	"os"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/app"
)

func main() {
	os.Exit(app.Main(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
