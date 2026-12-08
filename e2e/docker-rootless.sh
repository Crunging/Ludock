#!/usr/bin/env bash
# The rootless journey uses the runner's three builds and an HTTPS nginx on the host.
set -euo pipefail
if [[ ${RUNNER_ENVIRONMENT:-} != github-hosted || ${LUDOCK_DOCKER_E2E:-} != disposable-daemon ]]; then
  echo "Rootless journey setup needs a disposable GitHub-hosted runner." >&2
  exit 1
fi

engine=$(dpkg-query -W -f='${Version}' docker-ce)
# The runner has Docker's engine but not the repository its other packages come from.
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
# shellcheck source=/dev/null
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" |
  sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update -qq
sudo apt-get install -y --no-install-recommends "docker-ce-rootless-extras=$engine" uidmap slirp4netns nginx libnss3-tools
sudo modprobe ip_tables
sudo loginctl enable-linger "$(id -un)"
uid=$(id -u)
sudo systemctl start "user@$uid.service"
export XDG_RUNTIME_DIR="/run/user/$uid"
export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
dockerd-rootless-setuptool.sh install --force
export DOCKER_HOST="unix://$XDG_RUNTIME_DIR/docker.sock"
docker info --format '{{json .SecurityOptions}}' | jq -e 'index("name=rootless") != null'
docker --host unix:///var/run/docker.sock image save "$LUDOCK_TEST_IMAGE" "$LUDOCK_TEST_NEXT_IMAGE" "$LUDOCK_TEST_UNHEALTHY_IMAGE" | docker image load

cert="$RUNNER_TEMP/localhost.crt"
key="$RUNNER_TEMP/localhost.key"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost -keyout "$key" -out "$cert" \
  -addext subjectAltName=DNS:localhost -addext basicConstraints=CA:FALSE -addext extendedKeyUsage=serverAuth
nss="$HOME/.pki/nssdb"
mkdir -p "$nss"
if [[ ! -f "$nss/cert9.db" ]]; then certutil -N -d "sql:$nss" --empty-password; fi
certutil -A -d "sql:$nss" -n ludock-journey -t 'P,,' -i "$cert"

location="$RUNNER_TEMP/ludock-location.conf"
sed -n -f - docs/REFERENCE.md > "$location" <<'SED'
/^```nginx$/,/^```$/ { /^```/!p; }
SED
test -s "$location"
sudo tee /etc/nginx/conf.d/ludock.conf > /dev/null <<EOF
server {
    listen 127.0.0.1:8443 ssl;
    server_name localhost;
    ssl_certificate $cert;
    ssl_certificate_key $key;
    include $location;
}
EOF
sudo nginx -t
sudo systemctl reload-or-restart nginx
{
  echo "DOCKER_HOST=$DOCKER_HOST"
  echo "NODE_EXTRA_CA_CERTS=$cert"
  echo "LUDOCK_E2E_URL=https://localhost:8443"
} >> "$GITHUB_ENV"
