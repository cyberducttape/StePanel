#!/usr/bin/env bash

# Persist the policy labels required for Apache to read StePanel's generated
# configuration. restorecon alone cannot fix these paths unless this mapping
# exists; otherwise a file atomically renamed from mktemp keeps tmp_t.
install_apache_config_selinux_labels() {
  local path pattern
  command -v matchpathcon >/dev/null 2>&1 || { echo 'matchpathcon is required to verify Apache configuration SELinux labels' >&2; return 1; }
  for path in /etc/httpd/conf.d/stepanel-sites /etc/httpd/conf.d/stepanel-proxy; do
    pattern="${path}(/.*)?"
    if ! semanage fcontext -a -t httpd_config_t "$pattern" 2>/dev/null; then
      semanage fcontext -m -t httpd_config_t "$pattern" || {
        echo "could not register Apache configuration SELinux mapping: $pattern" >&2
        return 1
      }
    fi
    restorecon -RF -- "$path" || {
      echo "could not apply Apache configuration SELinux labels: $path" >&2
      return 1
    }
    matchpathcon -V "$path" || {
      echo "Apache configuration directory label does not match policy: $path" >&2
      matchpathcon "$path" >&2 || true
      ls -ldZ -- "$path" >&2 || true
      return 1
    }
  done
}
