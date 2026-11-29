package cmd

import (
	"github.com/noosxe/pc-dashboard-server/pkg/notifications"
	"github.com/spf13/cobra"
)

// internalCmd groups commands the server runs on itself.
var internalCmd = &cobra.Command{
	Use:    "internal",
	Short:  "Commands used by the server itself",
	Hidden: true,
}

var renderSVGCmd = &cobra.Command{
	Use:          "render-svg",
	Short:        "Render the SVG on standard input to a PNG on standard output",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return notifications.RunSVGWorker(cmd.InOrStdin(), cmd.OutOrStdout())
	},
}

func init() {
	internalCmd.AddCommand(renderSVGCmd)
	RootCmd.AddCommand(internalCmd)
}
