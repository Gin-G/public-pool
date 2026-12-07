# Public Pool desktop: a Linux desktop (XFCE) in the browser (ADR-0034, ADR-0007).
#
# TigerVNC's Xvnc draws the desktop, listening on localhost only with no VNC
# password; websockify serves noVNC and relays its WebSocket to Xvnc. The hub
# signs people in and only the site's agent can reach the pod
# (NetworkPolicy), so the desktop has no login of its own.
#
# Runs as any non-root uid under Pod Security `restricted`: no setuid, no
# capabilities, nothing written outside $HOME and /tmp. The hub strips the
# session's /s/<route>/ prefix (kind `desktop`); index.html points noVNC's
# WebSocket back under it.
#
# Pins (ADR-0027 §6): the base by digest, Debian packages from one
# snapshot.debian.org date (apt checks the archive's signatures).
FROM docker.io/library/debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ARG SNAPSHOT=20261201T000000Z
RUN printf 'Types: deb\nURIs: http://snapshot.debian.org/archive/debian/%s\nSuites: trixie trixie-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\nTypes: deb\nURIs: http://snapshot.debian.org/archive/debian-security/%s\nSuites: trixie-security\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
      "$SNAPSHOT" "$SNAPSHOT" > /etc/apt/sources.list.d/debian.sources \
 && apt-get -o Acquire::Check-Valid-Until=false update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      tigervnc-standalone-server novnc python3-websockify \
      xfce4-session xfwm4 xfce4-panel xfdesktop4 xfce4-terminal thunar \
      dbus-x11 at-spi2-core adwaita-icon-theme fonts-dejavu-core \
      firefox-esr ca-certificates less nano procps \
 && apt-get purge -y xfce4-screensaver light-locker 2>/dev/null || true \
 && rm -rf /var/lib/apt/lists/* \
 # No setuid or setgid programs: nothing here may gain privileges.
 && find / -xdev -perm /6000 -type f -exec chmod a-s {} + 2>/dev/null || true

COPY index.html /usr/share/novnc/index.html
COPY pp-desktop /usr/local/bin/pp-desktop
RUN chmod 0755 /usr/local/bin/pp-desktop && chmod 0644 /usr/share/novnc/index.html

ENV PP_DESKTOP_PORT=6080 PP_GEOMETRY=1600x900
EXPOSE 6080
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/pp-desktop"]
