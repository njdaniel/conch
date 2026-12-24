#!/bin/bash
# Host side: create one disposable bench VM (libvirt user session, 2 vCPU pinned,
# 4 GiB, 40 GB qcow2 overlay over the verified Ubuntu 24.04 cloud image, QEMU
# user-mode networking with SSH forwarded to 127.0.0.1 only). Refuses any name
# that is not bench3013-*.
# usage: BENCH_DIR=<scratch> create-vm.sh <name> <host cpu a> <host cpu b> <ssh port>
set -euo pipefail
NAME=$1 C0=$2 C1=$3 PORT=$4
case "$NAME" in bench3013-*) ;; *) echo "refusing: $NAME is not bench3013-*" >&2; exit 1 ;; esac
B=${BENCH_DIR:?set BENCH_DIR}
DISKS=$B/bench3013-disks
mkdir -p "$DISKS"
qemu-img create -q -f qcow2 -F qcow2 -b "$B/img/ubuntu-24.04-server-cloudimg-amd64.img" "$DISKS/$NAME.qcow2" 40G
sed -e "s/^hostname: .*/hostname: $NAME/" \
    -e "s#<public key generated per run>#$(cat "$B/keys/id_bench.pub")#" \
    "$B/scripts/cloud-init-user-data.yaml" > "$DISKS/$NAME-user-data.yaml"
virt-install --connect qemu:///session --name "$NAME" --memory 4096 --vcpus 2 \
  --cputune "vcpupin0.vcpu=0,vcpupin0.cpuset=$C0,vcpupin1.vcpu=1,vcpupin1.cpuset=$C1" \
  --cpu host-passthrough --osinfo detect=off,require=off --controller usb,model=none \
  --disk "path=$DISKS/$NAME.qcow2,bus=virtio,cache=none" --import \
  --network none \
  --qemu-commandline="-netdev user,id=n0,hostfwd=tcp:127.0.0.1:$PORT-:22 -device virtio-net-pci,netdev=n0,bus=pci.0,addr=0x10" \
  --cloud-init "user-data=$DISKS/$NAME-user-data.yaml" \
  --graphics none --noautoconsole >/dev/null
echo "created $NAME"
