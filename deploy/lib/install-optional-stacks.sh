#!/usr/bin/env bash
# shellcheck shell=bash

# Sourced by install.sh: the optional mail, FTP, and ModSecurity stacks,
# installed when the operator selects them. They use install.sh's globals and
# package helpers at call time; install.sh journals each as manual-recovery
# work before calling it.

install_mail_stack() {
  local service
  if [[ "$PKG" == "apt" ]]; then
    export DEBIAN_FRONTEND=noninteractive
    install_apt_packages exim4 dovecot-core dovecot-imapd spamd
  else
    dnf install -y exim dovecot spamassassin
  fi
  install -d -m 0750 "$DATA_DIR/mail"
  # Package scripts can start partially installed services even when the
  # operator asked to install mail without activating new services. Restore
  # the pre-install state; explicit activation runs only after core commit.
  for service in "$MAIL_EXIM_SERVICE" dovecot "$MAIL_SPAM_SERVICE"; do
    install_restore_service_state "$service" || return
  done
  if [[ "$ACTIVATE_MAIL" == "0" ]]; then
    [[ "$MAIL_EXIM_PREEXISTING" == "1" ]] || systemctl disable --now "$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)" 2>/dev/null || true
    [[ "$MAIL_DOVECOT_PREEXISTING" == "1" ]] || systemctl disable --now dovecot 2>/dev/null || true
    [[ "$MAIL_SPAM_PREEXISTING" == "1" ]] || systemctl disable --now "$MAIL_SPAM_SERVICE" 2>/dev/null || true
  fi
}

install_ftp_stack() {
  local config backup pam_config pam_staged
  if [[ "$FTP_PREEXISTING" == "1" && "$ACTIVATE_FTP" == "0" ]]; then
    echo "Existing vsftpd installation detected; preserving its configuration and service state."
    return
  fi
  pam_config=/etc/pam.d/stepanel-vsftpd
  if [[ -L $pam_config || ( -e $pam_config && ! -f $pam_config ) ]]; then
    echo "Refusing unsafe StePanel vsftpd PAM service path: $pam_config" >&2
    return 1
  fi
  if [[ -e $pam_config ]] && ! grep -Fq '# Managed by StePanel.' "$pam_config"; then
    echo "Refusing to replace an unmanaged PAM service: $pam_config" >&2
    return 1
  fi
  if [[ "$PKG" == "apt" ]]; then
    export DEBIAN_FRONTEND=noninteractive
    install_apt_packages vsftpd
    config="/etc/vsftpd.conf"
  else
    dnf install -y vsftpd
    config="/etc/vsftpd/vsftpd.conf"
  fi
  backup="${config}.bak.$(date -u +%Y%m%d%H%M%S)"
  [[ -e "$config" ]] && cp -p "$config" "$backup"
  install -d -m 0750 /etc/vsftpd
  cat > "$config" <<EOF
# Managed by StePanel. Review and enable FTPS before internet exposure.
listen=YES
listen_ipv6=NO
anonymous_enable=NO
local_enable=YES
write_enable=YES
local_umask=022
chroot_local_user=YES
allow_writeable_chroot=YES
check_shell=NO
userlist_enable=YES
userlist_deny=NO
userlist_file=/etc/vsftpd/stepanel.users
pam_service_name=stepanel-vsftpd
secure_chroot_dir=/var/run/vsftpd/empty
pasv_min_port=$FTP_PASSIVE_MIN
pasv_max_port=$FTP_PASSIVE_MAX
use_localtime=YES
xferlog_enable=YES
log_ftp_protocol=YES
EOF
  install -d -m 0755 -o root -g root /var/run/vsftpd /var/run/vsftpd/empty
  if [[ ! -e /etc/vsftpd/stepanel.users ]]; then
    install -m 0600 -o root -g root /dev/null /etc/vsftpd/stepanel.users
  else
    chown root:root /etc/vsftpd/stepanel.users
    chmod 0600 /etc/vsftpd/stepanel.users
  fi
  if [[ "$ACTIVATE_FTP" == "1" ]]; then
    printf 'ssl_enable=YES\nallow_anon_ssl=NO\nforce_local_data_ssl=YES\nforce_local_logins_ssl=YES\nssl_tlsv1=YES\nssl_sslv2=NO\nssl_sslv3=NO\nrsa_cert_file=%s\nrsa_private_key_file=%s\n' "$FTP_CERT_FILE" "$FTP_KEY_FILE" >> "$config"
  else
    printf 'ssl_enable=NO\n' >> "$config"
  fi
  if ! stepanel_validate_vsftpd_config "$(command -v vsftpd)" "$config"; then
    if [[ -e "$backup" ]]; then
      mv -f "$backup" "$config"
    else
      rm -f "$config"
    fi
    echo "vsftpd rejected its configuration; changes were rolled back." >&2
    return 1
  fi
  if [[ "$ACTIVATE_FTP" == "0" && "$FTP_PREEXISTING" == "0" ]]; then
    systemctl disable --now vsftpd 2>/dev/null || true
  fi
  pam_staged=$(mktemp /etc/pam.d/.stepanel-vsftpd.XXXXXX)
  if [[ "$PKG" == "apt" ]]; then
    cat > "$pam_staged" <<'EOF'
# Managed by StePanel. Local site accounts intentionally use nologin shells.
auth required pam_listfile.so item=user sense=allow file=/etc/vsftpd/stepanel.users onerr=fail
@include common-auth
@include common-account
@include common-session
EOF
  else
    cat > "$pam_staged" <<'EOF'
# Managed by StePanel. Local site accounts intentionally use nologin shells.
auth required pam_listfile.so item=user sense=allow file=/etc/vsftpd/stepanel.users onerr=fail
auth include password-auth
account include password-auth
session include password-auth
EOF
  fi
  chown root:root "$pam_staged"
  chmod 0644 "$pam_staged"
  mv -f "$pam_staged" "$pam_config"
}

configure_modsecurity() {
  local apache_conf modsec_conf audit_log crs_load backup apache_backup
  if [[ "$PKG" == "apt" ]]; then
    install_apt_packages libapache2-mod-security2 modsecurity-crs
    a2enmod security2 >/dev/null
    apache_conf="/etc/apache2/conf-available/stepanel-modsecurity.conf"
    modsec_conf="/etc/modsecurity/stepanel.conf"
    audit_log="/var/log/apache2/modsec_audit.log"
  else
    dnf install -y mod_security mod_security_crs
    apache_conf="/etc/httpd/conf.d/stepanel-modsecurity.conf"
    modsec_conf="/etc/modsecurity.d/stepanel.conf"
    audit_log="/var/log/httpd/modsec_audit.log"
  fi
  install -d -m 0750 "$(dirname "$modsec_conf")"
  backup="${modsec_conf}.bak.$(date -u +%Y%m%d%H%M%S)"
  apache_backup="${apache_conf}.bak.$(date -u +%Y%m%d%H%M%S)"
  if [[ -e "$apache_conf" ]]; then cp -p "$apache_conf" "$apache_backup"; fi
  if [[ -e "$modsec_conf" ]]; then cp -p "$modsec_conf" "$backup"; fi
  printf 'SecRuleEngine %s\nSecAuditEngine RelevantOnly\nSecAuditLogType Serial\nSecAuditLog %s\nSecRequestBodyAccess On\nSecResponseBodyAccess Off\n' "$MODSEC_MODE" "$audit_log" > "$modsec_conf"
  crs_load=""
  for candidate in /usr/share/modsecurity-crs/owasp-crs.load /etc/modsecurity/owasp-crs.load /etc/modsecurity.d/owasp-crs.load; do
    if [[ -f "$candidate" ]]; then crs_load="$candidate"; break; fi
  done
  if [[ -n "$crs_load" ]]; then printf 'IncludeOptional %s\n' "$crs_load" >> "$modsec_conf"; fi
  printf 'IncludeOptional %s\n' "$modsec_conf" > "$apache_conf"
  if [[ "$PKG" == "apt" ]]; then a2enconf stepanel-modsecurity >/dev/null 2>&1 || true; fi
  if ! apachectl -t >/dev/null 2>&1 && ! httpd -t >/dev/null 2>&1; then
    if [[ -e "$backup" ]]; then mv -f "$backup" "$modsec_conf"; else rm -f "$modsec_conf"; fi
    if [[ -e "$apache_backup" ]]; then mv -f "$apache_backup" "$apache_conf"; else rm -f "$apache_conf"; fi
    if [[ "$PKG" == "apt" ]]; then a2disconf stepanel-modsecurity >/dev/null 2>&1 || true; fi
    echo "Apache rejected the ModSecurity configuration; changes were rolled back." >&2
    return 1
  fi
  echo "ModSecurity configured in $MODSEC_MODE mode${crs_load:+ with OWASP CRS}."
}
