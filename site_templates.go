package stepanel

// Site templates: the content each template stages into a new site's public
// root, including the Node.js starter application.

import (
	"context"
	"fmt"
	"os"
)

// siteTemplate fills a staged public root for a new site.
type siteTemplate struct {
	description string
	populate    func(ctx context.Context, a *App, site, staging string) error
}

var siteTemplates = map[string]siteTemplate{
	"php":       {description: "blank PHP site", populate: populateBlankPHPSite},
	"wordpress": {description: "new WordPress site", populate: populateEmptyWordPressSite},
	// A Git site starts empty and its deployment fills it. A Node site
	// starts with a dependency-free starter application, so the deployment
	// that follows creation has something to run (site_creation_deployment.go).
	"git":  {description: "new Git-deployed site", populate: populateEmptyWordPressSite},
	"node": {description: "new Node.js site", populate: populateNodeStarterSite},
}

func populateEmptyWordPressSite(_ context.Context, _ *App, _ string, _ string) error { return nil }

// blankPHPIndex is the placeholder page of a blank PHP site. It shows that
// PHP is executing for the site and names no product or domain.
const blankPHPIndex = `<?php
// Placeholder page created with the site. Replace it with your application.
$phpVersion = htmlspecialchars(PHP_VERSION, ENT_QUOTES, 'UTF-8');
?>
<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Site ready</title></head>
<body>
<h1>This site is ready</h1>
<p>PHP <?= $phpVersion ?> is serving this page. Upload your application to replace it.</p>
</body>
</html>
`

func populateBlankPHPSite(_ context.Context, _ *App, _ string, staging string) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return fmt.Errorf("open site staging: %w", err)
	}
	defer root.Close()
	file, err := root.OpenFile("index.php", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create index.php: %w", err)
	}
	if _, err := file.WriteString(blankPHPIndex); err != nil {
		_ = file.Close()
		return fmt.Errorf("write index.php: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync index.php: %w", err)
	}
	return file.Close()
}

// nodeStarterPackage and nodeStarterServer are the starter application of a
// new Node.js site: no dependencies, listening on the port the application
// unit sets in PORT. They name no product or domain.
const nodeStarterPackage = `{
  "name": "starter-application",
  "version": "1.0.0",
  "private": true,
  "description": "Starter application created with the site. Replace it with your own.",
  "scripts": {
    "start": "node server.js"
  }
}
`

const nodeStarterServer = `'use strict';
// Starter application created with the site. Replace it with your own; keep
// listening on the port in the PORT environment variable.
const http = require('node:http');

const port = Number(process.env.PORT);
if (!Number.isInteger(port) || port < 1 || port > 65535) {
  console.error('PORT must be set to the application port.');
  process.exit(1);
}

http.createServer((req, res) => {
  res.writeHead(200, { 'Content-Type': 'text/plain; charset=utf-8' });
  res.end('This application is running.\n');
}).listen(port, '127.0.0.1', () => {
  console.log('Listening on 127.0.0.1:' + port);
});
`

func populateNodeStarterSite(_ context.Context, _ *App, _ string, staging string) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return fmt.Errorf("open site staging: %w", err)
	}
	defer root.Close()
	for _, file := range []struct{ name, content string }{{"package.json", nodeStarterPackage}, {"server.js", nodeStarterServer}} {
		if err := writeNewStagedFile(root, file.name, file.content); err != nil {
			return err
		}
	}
	return nil
}

// writeNewStagedFile creates name in a staging root and syncs it.
func writeNewStagedFile(root *os.Root, name, content string) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close() // best-effort: the write already failed and staging is discarded
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close() // best-effort: the sync already failed and staging is discarded
		return fmt.Errorf("sync %s: %w", name, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	return nil
}
