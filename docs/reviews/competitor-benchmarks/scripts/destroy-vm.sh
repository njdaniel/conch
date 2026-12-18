#!/bin/bash
# Host side: destroy and undefine one bench VM with its storage. bench3013-* only.
# usage: BENCH_DIR=<scratch> destroy-vm.sh <name>
set -u
NAME=$1
case "$NAME" in bench3013-*) ;; *) echo "refusing: $NAME is not bench3013-*" >&2; exit 1 ;; esac
virsh -c qemu:///session destroy "$NAME" >/dev/null 2>&1
virsh -c qemu:///session undefine "$NAME" --remove-all-storage >/dev/null 2>&1
rm -f "${BENCH_DIR:?}/bench3013-disks/$NAME.qcow2" "${BENCH_DIR:?}/bench3013-disks/$NAME-user-data.yaml"
if virsh -c qemu:///session list --all --name | grep -qx "$NAME"; then echo "still defined: $NAME"; exit 1; fi
echo "destroyed $NAME"
