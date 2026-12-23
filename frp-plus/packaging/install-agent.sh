#!/bin/sh
# Installs frp-plus-agent on a Linux machine with systemd or on a Mac with Apple
# silicon, and registers the machine as a node of the monitor the script was
# downloaded from. The admin page shows the full command, the same for both. Its
# installation key also decides the region, and with it the frps the node
# connects its tunnels to. The key of the relays belongs to no region: such a
# machine only forwards ports for the lines and gets no frpc.toml:
#
#   curl -fsSL https://monitor.example.invalid/install/agent.sh | sh -s -- https://monitor.example.invalid <installation key>
#
# The command names no sudo: root does not need it, some systems lack it, and
# where the machine cannot resolve its own name sudo prints a warning that looks
# like a failed installation. Any other user is asked for sudo by the script.
#
# The admin page also generates a reinstall command for a node that exists
# already. It looks the same; its key makes the machine that node again instead
# of a new one.
#
# To remove the service and its files again (the node itself stays in the admin
# page, to be reinstalled or deleted there):
#
#   curl -fsSL https://monitor.example.invalid/install/agent.sh | sh -s -- uninstall
#
# The script is one function called on its last line, so a download that was
# cut short runs nothing.
set -eu

main() {
    # FRP_PLUS_ROOT moves everything the script writes under another directory.
    # The tests install into a temporary directory this way; sudo does not pass
    # the variable on, so a normal run writes to the paths below.
    root=${FRP_PLUS_ROOT:-}
    # Program and configuration share this directory. The directory and the
    # program belong to root, so the service cannot replace its own program; only
    # the two configuration files, which hold the tokens, belong to the service
    # user, on a relay the directory for its list of ports, and on a Mac the logs.
    home=$root/opt/frp-plus-agent
    system=$(uname -s)
    case "$system" in
        Linux) unit=$root/etc/systemd/system/frp-plus-agent.service ;;
        Darwin) unit=$root/Library/LaunchDaemons/frp-plus-agent.plist ;;
        *) fail "only Linux and macOS are supported" ;;
    esac

    if [ "${1:-}" = uninstall ]; then
        [ "$(id -u)" = 0 ] || fail "run this as root, or write 'sudo sh' instead of 'sh' in the command"
        if [ "$system" = Darwin ]; then
            launchctl bootout system/frp-plus-agent 2>/dev/null || true
            # The command can return before the agent has exited, and launchd
            # refuses to load the service again until then.
            while launchctl print system/frp-plus-agent >/dev/null 2>&1; do sleep 1; done
            rm -f "$unit"
        else
            systemctl disable --now frp-plus-agent.service 2>/dev/null || true
            rm -f "$unit"
            systemctl daemon-reload
        fi
        rm -rf "$home"
        echo "frp-plus-agent is removed. Its node stays in the admin page: generate a reinstall command there to bring it back, or delete it."
        return
    fi

    [ $# = 2 ] || fail "usage: agent.sh https://<monitor address> <installation key>"
    base=$1 key=$2
    # The address also becomes part of the agent's configuration file, so it is
    # limited to a host name with an optional port.
    host=${base#https://}
    case "$base" in https://?*) ;; *) fail "the monitor address must start with https://" ;; esac
    case "$host" in *[!A-Za-z0-9.:-]*) fail "the monitor address must be https://<host> without a path" ;; esac

    if [ "$(id -u)" != 0 ]; then
        command -v sudo >/dev/null || fail "run this as root"
        # The shell read this script from a pipe, so there is no file to hand to
        # sudo: fetch it again. It is complete before sudo starts, because an
        # empty script would count as a successful run.
        script=$(curl -fsSL "$base/install/agent.sh") || fail "the monitor does not offer the install script"
        printf '%s\n' "$script" | sudo sh -s -- "$@"
        return
    fi

    # Everything that can fail on this machine is checked before the monitor is
    # asked to register it, so a failed run leaves no node behind.
    if [ "$system" = Darwin ]; then
        # uname -m answers x86_64 in a terminal that runs under Rosetta.
        [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ] || fail "only Macs with Apple silicon are supported"
        version=$(sw_vers -productVersion)
        [ "${version%%.*}" -ge 15 ] || fail "macOS 15 or later is required, this is $version"
        # The service runs as the person who installs it. Creating a user of its
        # own can need a permission in the system settings.
        user=${SUDO_USER:-root}
        [ "$user" != root ] || fail "run the command as the user the agent should run as; it asks for sudo by itself"
        binary=frp-plus-agent-darwin-arm64 owner=$user sha256="shasum -a 256" tools="curl shasum launchctl"
    else
        case "$(uname -m)" in
            x86_64 | amd64) binary=frp-plus-agent-linux-amd64 ;;
            aarch64 | arm64) binary=frp-plus-agent-linux-arm64 ;;
            *) fail "unsupported processor: $(uname -m)" ;;
        esac
        # The node keeps a user of its own, so it can share a machine with an frps.
        user=frp-plus-agent
        owner=$user:$user sha256=sha256sum tools="curl sha256sum systemctl useradd"
    fi
    for tool in $tools; do
        command -v "$tool" >/dev/null || fail "$tool is required"
    done
    # Running the command twice would register the machine as a second node.
    # This configuration is the first file written after the registration. The
    # directory proves nothing: a refused registration leaves it with the program.
    if [ -e "$unit" ] || [ -e "$home/frp-plus-agent.toml" ]; then
        fail "frp-plus-agent is already installed here; run this script with 'uninstall' first"
    fi

    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    curl -fsSL -o "$work/SHA256SUMS" "$base/install/SHA256SUMS"
    curl -fsSL -o "$work/$binary" "$base/install/$binary"
    # The checksums come from the same address as the program: they catch a
    # damaged download, and TLS is what authenticates both.
    grep " $binary\$" "$work/SHA256SUMS" >"$work/sum" || fail "the monitor does not offer $binary"
    (cd "$work" && $sha256 -c sum >/dev/null) || fail "the downloaded program is damaged"

    [ "$system" = Darwin ] || id "$user" >/dev/null 2>&1 ||
        useradd --system --user-group --no-create-home --shell /usr/sbin/nologin "$user"
    install -d -m 755 "$home"
    install -m 755 "$work/$binary" "$home/frp-plus-agent"

    # The monitor creates the node, or finds the one a reinstall key belongs to,
    # and answers with a new token for it. The key is not used again here.
    answer=$(curl -fsS -H "Authorization: Bearer $key" --data-urlencode "name=$(uname -n)" "$base/agent/v1/enroll") ||
        fail "the monitor refused the registration (401: wrong, replaced, used or expired key, 429: too many attempts, 503: the monitor cannot register nodes yet)"
    field() { printf '%s\n' "$answer" | sed -n "s/^$1=//p"; }

    umask 077
    # The node's token is base64url.
    cat >"$home/frp-plus-agent.toml" <<EOF
endpoint = "wss://$host/agent/v1/ws"
token = "$(field token)"
EOF
    files="--plus-config $home/frp-plus-agent.toml"
    if [ -n "$(field frp_addr)" ]; then
        kind=node files="-c $home/frpc.toml $files"
        run=$files
        native_configuration
    else
        kind=relay run="relay $files"
        # The ports are chosen on the admin page. The file keeps the last list,
        # so the machine forwards after a restart without waiting for the monitor.
        cat >>"$home/frp-plus-agent.toml" <<EOF

[forwarding]
file = "$home/state/forwards.json"
EOF
        mkdir "$home/state"
        chown "$owner" "$home/state"
    fi
    chown "$owner" "$home/"*.toml

    mkdir -p "$(dirname "$unit")"
    if [ "$system" = Darwin ]; then
        launchd_service
        check="launchctl print system/frp-plus-agent (logs: $home/logs)"
    else
        systemd_service
        check="systemctl status frp-plus-agent"
    fi
    echo "frp-plus-agent is installed as $kind $(field id) and shows up in the admin page within a few seconds."
    echo "Check it with: $check"
}

native_configuration() {
    # The FRP token is whatever the administrator chose, so the characters that
    # end or change a TOML string are escaped.
    frp_token=$(field frp_token | sed 's/[\\"]/\\&/g')
    # The native frpc configuration. Tunnels are added here, as FRP documents them.
    # frps wants every tunnel name once among all nodes. It gets the user in front
    # of it, so each node can call its tunnels ssh or ss-tcp.
    cat >"$home/frpc.toml" <<EOF
serverAddr = "$(field frp_addr)"
serverPort = $(field frp_port)
user = "$(field client_id)"
clientID = "$(field client_id)"
loginFailExit = false
auth.method = "token"
auth.token = "$frp_token"
EOF
}

systemd_service() {
    # The agent keeps the host's view of mounts and network, so the unit adds
    # no filesystem sandbox: one would change what the agent measures.
    cat >"$unit" <<EOF
[Unit]
Description=FRP Plus agent
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User=$user
Group=$user
UMask=0077
WorkingDirectory=$home
ExecStartPre=$home/frp-plus-agent verify $files
ExecStart=$home/frp-plus-agent $run
Restart=on-failure
RestartSec=5
TimeoutStopSec=10
KillSignal=SIGTERM
NoNewPrivileges=true
RestrictSUIDSGID=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
    chmod 644 "$unit"
    systemctl daemon-reload
    systemctl enable --now frp-plus-agent.service
}

launchd_service() {
    # launchd keeps no log, so frpc writes its own and starts a new file each day.
    # What the program prints before it has read its configuration goes to
    # launchd.log, and so do the few lines of a relay.
    mkdir "$home/logs"
    chown "$owner" "$home/logs"
    [ "$kind" = relay ] || cat >>"$home/frpc.toml" <<EOF
log.to = "$home/logs/frp-plus-agent.log"
log.maxDays = 7
EOF
    # A daemon runs from the start of the machine, before anyone signs in, and
    # may reach the local network without asking. Interactive only means that
    # macOS does not slow the tunnels down as background work.
    cat >"$unit" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>frp-plus-agent</string>
    <key>UserName</key>
    <string>$user</string>
    <key>Umask</key>
    <string>077</string>
    <key>WorkingDirectory</key>
    <string>$home</string>
    <key>ProgramArguments</key>
    <array>
$(printf '        <string>%s</string>\n' "$home/frp-plus-agent" $run)
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
    </dict>
    <key>ExitTimeOut</key>
    <integer>10</integer>
    <key>ProcessType</key>
    <string>Interactive</string>
    <key>SoftResourceLimits</key>
    <dict>
        <key>NumberOfFiles</key>
        <integer>65536</integer>
    </dict>
    <key>StandardOutPath</key>
    <string>$home/logs/launchd.log</string>
    <key>StandardErrorPath</key>
    <string>$home/logs/launchd.log</string>
</dict>
</plist>
EOF
    chmod 644 "$unit"
    # A service that was once disabled stays so across installations.
    launchctl enable system/frp-plus-agent
    launchctl bootstrap system "$unit"
}

fail() {
    echo "install: $1" >&2
    exit 1
}

main "$@"
