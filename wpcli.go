package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// runWordPress runs one named wp-cli operation against a managed site.
// wp-cli loads wp-config.php and WordPress core from the site tree, so in
// production (and on lab hosts using the broker) it runs through the root
// broker as the site's isolated user: tenant PHP must never execute with the
// panel's privileges. Development hosts run the configured wp-cli directly
// with the same arguments.
// errWordPressBrokerUnavailable marks a WordPress request the root broker
// could not run at all, as opposed to one WP-CLI ran and answered.
var errWordPressBrokerUnavailable = errors.New("the root broker could not run the WordPress request")

func runWordPress(ctx context.Context, cfg Config, request rootbroker.WordPressRequest) (rootbroker.WordPressResponse, error) {
	args, err := rootbroker.WordPressArgs(&request)
	if err != nil {
		return rootbroker.WordPressResponse{}, err
	}
	if cfg.Production || labDirectRootBrokerEnabled() {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return rootbroker.WordPressResponse{}, fmt.Errorf("%w: %w", errWordPressBrokerUnavailable, err)
		}
		response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "wordpress", WordPress: &request})
		if err != nil {
			return rootbroker.WordPressResponse{}, fmt.Errorf("%w: %w", errWordPressBrokerUnavailable, err)
		}
		if !response.OK {
			if !response.Observation.ValidFor(response.ErrorCategory) {
				return rootbroker.WordPressResponse{}, fmt.Errorf("%w: unverified diagnostic response", errWordPressBrokerUnavailable)
			}
			switch response.ErrorCategory {
			case "database_permissions":
				return rootbroker.WordPressResponse{}, errors.New("Tenant WP-CLI reported database permissions failure; independently verify before changing privileges")
			case "database_tables":
				return rootbroker.WordPressResponse{}, errors.New("Tenant WP-CLI reported table check failure; independently verify before any repair")
			case "database_authentication":
				return rootbroker.WordPressResponse{}, errors.New("WordPress database authentication failed")
			case "database_missing":
				return rootbroker.WordPressResponse{}, errors.New("WordPress database does not exist")
			case "database_unavailable":
				return rootbroker.WordPressResponse{}, errors.New("WordPress database could not connect")
			default:
				return rootbroker.WordPressResponse{}, fmt.Errorf("%w: %s", errWordPressBrokerUnavailable, response.Error)
			}
		}
		if len(response.Details) == 0 {
			return rootbroker.WordPressResponse{}, fmt.Errorf("%w: missing WordPress response", errWordPressBrokerUnavailable)
		}
		var result *rootbroker.WordPressResponse
		if len(response.Details) > 0 {
			if err := json.Unmarshal(response.Details, &result); err != nil {
				return rootbroker.WordPressResponse{}, fmt.Errorf("%w: decode WordPress response: %w", errWordPressBrokerUnavailable, err)
			}
		}
		if result == nil {
			return rootbroker.WordPressResponse{}, fmt.Errorf("%w: null WordPress response", errWordPressBrokerUnavailable)
		}
		return *result, nil
	}
	root, err := siteDocRoot(cfg, request.Site)
	if err != nil {
		return rootbroker.WordPressResponse{}, err
	}
	commandCtx, cancel := context.WithTimeout(ctx, rootbroker.RequestTimeout(&rootbroker.Request{RequestType: "wordpress", WordPress: &request}))
	defer cancel()
	cmd := exec.CommandContext(commandCtx, cfg.WPCLI, append([]string{"--path=" + root, "--no-color"}, args...)...)
	output, runErr := runBoundedCommandInput(commandCtx, cmd, strings.NewReader(request.Secret+"\n"))
	result := rootbroker.WordPressResponse{Output: string(output)}
	if request.Action == "maintenance-status" {
		result.Active, runErr = rootbroker.WordPressMaintenanceActive(runErr)
	}
	if runErr != nil {
		return rootbroker.WordPressResponse{}, fmt.Errorf("WordPress %s failed: %w", request.Action, runErr)
	}
	return result, nil
}
