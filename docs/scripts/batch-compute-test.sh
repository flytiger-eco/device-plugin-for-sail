#!/bin/bash
# Run the single-node compute test on all 8 PPU nodes in parallel.
# Usage: bash batch-compute-test.sh

set -e

echo ">>> Submitting compute test Jobs for 8 nodes"
for i in $(seq 1 8); do
  sed "s/hyper-node-ppu-1/hyper-node-ppu-${i}/g; s/ppu-compute-test-1/ppu-compute-test-${i}/g" \
    "$(dirname "$0")/../yaml/ppu-compute-test.yaml" | kubectl apply -f -
done

echo ">>> Waiting for all jobs to complete (up to 300s)"
kubectl wait --for=condition=complete job -l test=ppu-compute --timeout=300s

echo ""
echo ">>> Test result summary"
for i in $(seq 1 8); do
  STATUS=$(kubectl logs "job/ppu-compute-test-${i}" 2>&1 | grep -c "ALL TESTS PASSED" || true)
  if [ "$STATUS" -ge 1 ]; then
    echo "  node-${i}: PASS"
  else
    echo "  node-${i}: FAIL"
    kubectl logs "job/ppu-compute-test-${i}" 2>&1 | grep -E "FAIL|Error" | head -3
  fi
done

echo ""
echo ">>> Cleaning up test Jobs"
kubectl delete jobs -l test=ppu-compute
