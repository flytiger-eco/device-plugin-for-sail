"""
PPU M890P single-node 8-device NCCL all_reduce test.
Usage: torchrun --standalone --master_addr=127.0.0.1 --master_port=29500 --nproc_per_node=8 nccl_test.py
"""
import os
import time
import torch
import torch.distributed as dist


def main():
    local_rank = int(os.environ["LOCAL_RANK"])
    torch.cuda.set_device(local_rank)
    dist.init_process_group(backend="nccl")

    # Correctness check: all_reduce sum
    tensor = torch.ones(1024 * 1024, device=f"cuda:{local_rank}") * (local_rank + 1)
    dist.all_reduce(tensor, op=dist.ReduceOp.SUM)
    expected = sum(range(1, dist.get_world_size() + 1))
    assert torch.allclose(tensor, torch.full_like(tensor, expected)), \
        f"Rank {local_rank}: expected {expected}, got {tensor[0].item()}"
    if local_rank == 0:
        print(f"NCCL all_reduce correctness OK: world_size={dist.get_world_size()}, result={tensor[0].item()}")

    # Bandwidth test: 256M floats (1GB) x 10 iterations
    size = 256 * 1024 * 1024
    buf = torch.randn(size, device=f"cuda:{local_rank}")
    torch.cuda.synchronize()
    start = time.time()
    for _ in range(10):
        dist.all_reduce(buf)
    torch.cuda.synchronize()
    elapsed = time.time() - start
    data_gb = size * 4 * 10 / 1e9
    algbw = data_gb / elapsed
    busbw = algbw * 2 * (dist.get_world_size() - 1) / dist.get_world_size()
    if local_rank == 0:
        print(f"AllReduce 1GB x10: {elapsed:.2f}s, algBW={algbw:.2f} GB/s, busBW={busbw:.2f} GB/s")
        print("PASS: NCCL intra-node test completed")

    dist.destroy_process_group()


if __name__ == "__main__":
    main()
