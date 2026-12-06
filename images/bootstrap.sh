#!/bin/sh
# One-time bootstrap (decision Q46): o3's own pipeline runs on the images it publishes, so the
# first ones are pushed by hand. Run from the repository root after `docker login`:
#   ORG=o3hub sh images/bootstrap.sh
# Afterwards the pipeline rebuilds and republishes every image itself.
set -eu
ORG=${ORG:-o3hub}

build() { # build <dir> <name> <moving tag>
	docker buildx build --load --build-arg "BASE_IMAGE=$ORG/o3-base:1" \
		-f "images/$1/Dockerfile" -t "$ORG/$2:$3" .
	docker push "$ORG/$2:$3"
}

build base o3-base 1
build docker-buildx docker-buildx 27
build go-1.27 go 1.27
echo "bootstrap done: $ORG/o3-base:1, $ORG/docker-buildx:27, $ORG/go:1.27"
