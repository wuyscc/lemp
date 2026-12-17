package sys

import (
	"context"
	"fmt"
	"strings"
)

// IsNFTTableLine reports whether a line from `nft list ruleset` declares a table.
func IsNFTTableLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "table ")
}

// NFTRulesetActive reports whether `nft list ruleset` outputs at least one table.
// A missing or failing nft binary returns (false, nil); only a cancelled or
// timed-out context returns an error.
func NFTRulesetActive(ctx context.Context, r Runner) (bool, error) {
	res, err := r.Run(ctx, Cmd{Name: "nft", Args: []string{"list", "ruleset"}})
	if cerr := ctx.Err(); cerr != nil {
		return false, fmt.Errorf("checking nftables: %w", cerr)
	}
	if err != nil {
		return false, nil
	}
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		if IsNFTTableLine(line) {
			return true, nil
		}
	}
	return false, nil
}
