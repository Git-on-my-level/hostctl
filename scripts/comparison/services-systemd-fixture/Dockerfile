FROM debian:13@sha256:34cd9e9fd437c0a095ec39cb2e73422c9f30821b0d0848ed74fd0d43bae4d958

RUN printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d \
 && chmod 755 /usr/sbin/policy-rc.d \
 && apt-get update \
 && apt-get install -y --no-install-recommends systemd dbus-user-session ca-certificates git procps \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /usr/sbin/policy-rc.d \
 && useradd --create-home --uid 1000 fixture \
 && mkdir -p /var/lib/systemd/linger /home/fixture/.config/systemd/user/default.target.wants \
 && touch /var/lib/systemd/linger/fixture \
 && printf '0123456789abcdef0123456789abcdef\n' > /etc/machine-id

COPY fixture-running.service /home/fixture/.config/systemd/user/fixture-running.service
COPY fixture-dormant.service /home/fixture/.config/systemd/user/fixture-dormant.service
RUN ln -s ../fixture-running.service /home/fixture/.config/systemd/user/default.target.wants/fixture-running.service \
 && chown -R fixture:fixture /home/fixture/.config

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
