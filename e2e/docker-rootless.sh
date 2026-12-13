#!/usr/bin/env bash
# The rootless journey uses the runner's builds and an HTTPS nginx on the host.
set -euo pipefail
if [[ ${RUNNER_ENVIRONMENT:-} != github-hosted || ${LUDOCK_DOCKER_E2E:-} != disposable-daemon ]]; then
  echo "Rootless journey setup needs a disposable GitHub-hosted runner." >&2
  exit 1
fi

uid=$(id -u)
export XDG_RUNTIME_DIR="/run/user/$uid"
export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
socket="unix://$XDG_RUNTIME_DIR/docker.sock"
cert="$RUNNER_TEMP/localhost.crt"

if [[ ${1:-} == --load ]]; then
  shift
  docker --host unix:///var/run/docker.sock image save "$@" | docker --host "$socket" image load
  {
    echo "DOCKER_HOST=$socket"
    echo "NODE_EXTRA_CA_CERTS=$cert"
    echo "LUDOCK_E2E_URL=https://localhost:8443"
  } >> "$GITHUB_ENV"
  exit 0
fi

[[ ${1:-} == --prepare ]]
engine=$(dpkg-query -W -f='${Version}' docker-ce)
# The runner has Docker's engine but needs its repository for matching rootless tools.
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc

# An outage at an unrelated runner repository can fail the entire apt update.
sources=$(mktemp -d "$RUNNER_TEMP/apt-XXXXXX")
for file in /etc/apt/sources.list.d/ubuntu.{list,sources}; do
  if [[ -f $file ]]; then ln -s "$file" "$sources/"; fi
done
# shellcheck source=/dev/null
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" > "$sources/docker.list"
apt=(sudo apt-get -o "Dir::Etc::sourceparts=$sources")
"${apt[@]}" update -qq
"${apt[@]}" install -y --no-install-recommends "docker-ce-rootless-extras=$engine" uidmap slirp4netns nginx libnss3-tools
sudo modprobe ip_tables
sudo loginctl enable-linger "$(id -un)"
sudo systemctl start "user@$uid.service"
# The image build still uses the default Docker context.
export DOCKER_CONFIG="$RUNNER_TEMP/rootless-docker-config"
mkdir -p "$DOCKER_CONFIG"
dockerd-rootless-setuptool.sh install --force
docker --host "$socket" info --format '{{json .SecurityOptions}}' | jq -e 'index("name=rootless") != null'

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
