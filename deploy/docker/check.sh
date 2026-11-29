#!/bin/sh
# Checks the release Docker image: it starts with the starter configuration,
# runs as a user that is not root, becomes healthy, and answers /healthz
# from the host. Run it after "make image". It waits up to 60 seconds.
set -eu

IMAGE=${IMAGE:-tollgate:local}
NAME=tollgate-image-check-$$
PORT=${PORT:-18080}
WORK=$(mktemp -d)

cleanup() {
	docker rm -f "$NAME" >/dev/null 2>&1 || true
	rm -rf "$WORK"
}
trap cleanup EXIT

docker run --rm "$IMAGE" version
docker run --rm "$IMAGE" init >"$WORK/tollgate.yaml"
chmod 0644 "$WORK/tollgate.yaml"

# The fake key lets the starter configuration load. No request goes to a
# provider.
docker run --detach --name "$NAME" \
	--env ANTHROPIC_API_KEY=fake \
	--publish "127.0.0.1:$PORT:8080" \
	--volume "$WORK/tollgate.yaml:/etc/tollgate/tollgate.yaml:ro" \
	"$IMAGE" >/dev/null

user=$(docker inspect --format '{{.Config.User}}' "$NAME")
case "$user" in
"" | 0 | 0:* | root | root:*)
	echo "check failed: the image runs as root (user \"$user\")" >&2
	exit 1
	;;
esac
echo "ok: the image runs as user $user"

i=0
until [ "$(docker inspect --format '{{.State.Health.Status}}' "$NAME")" = healthy ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ] || [ "$(docker inspect --format '{{.State.Running}}' "$NAME")" != true ]; then
		echo "check failed: the container did not become healthy" >&2
		docker inspect --format '{{json .State.Health}}' "$NAME" >&2 || true
		docker logs "$NAME" >&2 || true
		exit 1
	fi
	sleep 2
done
echo "ok: the HEALTHCHECK passes"

curl -fsS "http://127.0.0.1:$PORT/healthz"
echo
echo "ok: /healthz answers from the host"
echo "The image works."
