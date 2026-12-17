#!/usr/bin/env bash
set -euo pipefail

IMG_FILE="/tmp/iocost_test_disk.img"
IMG_SIZE="2G"
CGROUP_ROOT="/sys/fs/cgroup"
DB_SLICE="db.slice"
NOISY_SLICE="noisy.slice"
LOOP_DEV=""

cleanup() {
    echo ""
    echo "==> Cleaning up test environment..."
    pkill -f "fio --name=db_sim" 2>/dev/null || true
    pkill -f "fio --name=noisy_sim" 2>/dev/null || true
    sleep 1

    if [[ -n "$LOOP_DEV" ]] && losetup "$LOOP_DEV" &>/dev/null; then
        MAJ_MIN=$(lsblk -no MAJ:MIN "$LOOP_DEV" | tr -d ' ')
        echo "$MAJ_MIN enable=0" > "${CGROUP_ROOT}/io.cost.qos" 2>/dev/null || true
        losetup -d "$LOOP_DEV"
        echo "==> Detached $LOOP_DEV"
    fi

    rmdir "${CGROUP_ROOT}/${DB_SLICE}" 2>/dev/null || true
    rmdir "${CGROUP_ROOT}/${NOISY_SLICE}" 2>/dev/null || true
    rm -f "$IMG_FILE"
    echo "==> Done."
}
trap cleanup EXIT

if [[ $EUID -ne 0 ]]; then
    echo "Error: Run as root (sudo $0)"
    exit 1
fi

for cmd in fio losetup lsblk; do
    if ! command -v "$cmd" &>/dev/null; then
        echo "Error: Missing '$cmd'. Install it first (e.g., apt install fio util-linux)."
        exit 1
    fi
done

if [[ ! -f "${CGROUP_ROOT}/io.cost.qos" ]]; then
    echo "Error: Kernel lacks CONFIG_BLK_CGROUP_IOCOST or cgroup v2 is not mounted."
    exit 1
fi

echo "==> Creating ${IMG_SIZE} test image at ${IMG_FILE}..."
truncate -s "$IMG_SIZE" "$IMG_FILE"
LOOP_DEV=$(losetup --find --show --direct-io=on "$IMG_FILE")
MAJ_MIN=$(lsblk -no MAJ:MIN "$LOOP_DEV" | tr -d ' ')
echo "==> Attached virtual disk: ${LOOP_DEV} (MAJ:MIN = ${MAJ_MIN})"

echo "+io" > "${CGROUP_ROOT}/cgroup.subtree_control" 2>/dev/null || true
mkdir -p "${CGROUP_ROOT}/${DB_SLICE}"
mkdir -p "${CGROUP_ROOT}/${NOISY_SLICE}"

echo "1000" > "${CGROUP_ROOT}/${DB_SLICE}/io.weight"
echo "50"   > "${CGROUP_ROOT}/${NOISY_SLICE}/io.weight"

echo ""
echo "=================================================================="
echo " READY! In a SECOND terminal, start your tuner with:"
echo ""
echo "   sudo ./bin/psi-iocost-tuner --dev ${MAJ_MIN} --protect ${DB_SLICE} --target-lat 2000 --init-model"
echo ""
echo " Press ENTER here once the tuner is running (or to run baseline)..."
echo "=================================================================="
read -r

echo ""
echo "==> [PHASE 1 - 10s] Starting simulated DB (${DB_SLICE}) without contention..."
(
    echo $BASHPID > "${CGROUP_ROOT}/${DB_SLICE}/cgroup.procs"
    exec fio --name=db_sim \
        --filename="$LOOP_DEV" \
        --direct=1 \
        --rw=randread \
        --bs=4k \
        --iodepth=4 \
        --ioengine=libaio \
        --runtime=35 \
        --time_based \
        --group_reporting \
        --status-interval=2 \
        --minimal | awk -F';' '{print "[DB] IOPS:", $8, "| p99 lat (us):", $29}'
) &
DB_PID=$!

sleep 10

echo ""
echo "==> [PHASE 2 - 25s] Starting NOISY NEIGHBOR (${NOISY_SLICE}) - heavy sequential write!"
(
    echo $BASHPID > "${CGROUP_ROOT}/${NOISY_SLICE}/cgroup.procs"
    exec fio --name=noisy_sim \
        --filename="$LOOP_DEV" \
        --direct=1 \
        --rw=write \
        --bs=1M \
        --iodepth=32 \
        --ioengine=libaio \
        --runtime=25 \
        --time_based \
        >/dev/null 2>&1
) &
NOISY_PID=$!

wait "$DB_PID" || true
wait "$NOISY_PID" || true
