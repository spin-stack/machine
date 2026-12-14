// SPDX-License-Identifier: Apache-2.0

package scan

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// everyIssue is the --limit a listing of the issues asks for: more than the repository has, so that
// the listing is every issue.
const everyIssue = 10000

// Issues are every issue of the repository gh runs against, open or closed, newest first, with the
// JSON fields named. A verb that opens an issue looks for one of its title among them first, and a
// listing of the newest few hundred is not every issue: one older than those was opened again
// (#1057). Every issue and not a search: the search index lags the issues by minutes, and an issue
// it has not seen yet is one opened again. An answer as long as the limit is refused, not read as
// every issue.
func Issues[T any](gh func(args ...string) ([]byte, error), fields string) ([]T, error) {
	out, err := gh("issue", "list", "--state", "all", "--limit", strconv.Itoa(everyIssue), "--json", fields)
	if err != nil {
		return nil, fmt.Errorf("listing issues: %w", err)
	}
	var issues []T
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("listing issues: %w", err)
	}
	if len(issues) >= everyIssue {
		return nil, fmt.Errorf("listing issues: %d, as many as were asked for and so maybe not every one", len(issues))
	}
	return issues, nil
}
