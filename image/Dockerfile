FROM debian:bookworm
RUN apt-get update && apt-get install -y --no-install-recommends build-essential gcc g++ make patch perl python3 rsync unzip bc cpio wget curl ca-certificates file git bzip2 xz-utils libncurses-dev sed gawk diffutils findutils tar gzip which binutils-arm-linux-gnueabi mtd-utils device-tree-compiler u-boot-tools flex bison libssl-dev kmod && rm -rf /var/lib/apt/lists/*
RUN useradd -m -u 1000 br
USER br
WORKDIR /home/br
