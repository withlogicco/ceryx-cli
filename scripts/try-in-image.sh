#!/bin/sh
# Try the CLI inside a real ceryx image.
#
#   scripts/try-in-image.sh v1.1.2          # interactive bash in the image
#   scripts/try-in-image.sh v1.1.2 --check  # run the standard checks and exit
#
# Builds a linux binary for the Docker host's architecture into bin/linux_<arch>/
# and mounts it as /usr/local/bin/ceryx in ghcr.io/withlogicco/ceryx:<tag>.
set -eu

if [ $# -lt 1 ]; then
	echo "usage: $0 <tag> [--check]" >&2
	exit 2
fi
tag=$1
image=ghcr.io/withlogicco/ceryx:$tag
cd "$(dirname "$0")/.."

arch=$(docker version --format '{{.Server.Arch}}')
docker buildx build --platform "linux/$arch" --output "bin/linux_$arch" .
run="docker run --rm --platform linux/$arch -v $PWD/bin/linux_$arch/ceryx:/usr/local/bin/ceryx --entrypoint bash"

if [ "${2:-}" != --check ]; then
	exec $run -it "$image"
fi

$run -i "$image" -s <<'EOF'
set -eux
ceryx --version
ceryx config get storage_backend sqlite_path pid_file
ceryx config render --dry-run | head -40
ceryx server start --detach
ceryx server status
sleep 1
ceryx routes set a.test app:80
ceryx routes ls
ceryx db migrate --list
ceryx db backup
ceryx server reload
ceryx server stop
set +e
ceryx server status
test $? -eq 3
EOF
