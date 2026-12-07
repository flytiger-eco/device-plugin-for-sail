"""
PPU M890P multi-node NCCL all_reduce test.
Usage: torchrun --nproc_per_node=8 --nnodes=2 --node_rank=$RANK --master_addr=$MASTER_ADDR --master_port=29500 nccl_multinode_test.py
"""
import os
import time
import torch
import torch.distributed as dist


def main():
    local_rank = int(os.environ["LOCAL_RANK"])
    global_rank = int(os.environ["RANK"])
    world_size = int(os.environ["WORLD_SIZE"])

    torch.cuda.set_device(local_rank)
    dist.init_process_group(backend="nccl")

    if global_rank == 0:
        print(f"world_size={world_size}, nnodes={world_size // 8}, nproc_per_node=8")

    # Correctness check: all_reduce sum
    tensor = torch.ones(1024 * 1024, device=f"cuda:{local_rank}") * (global_rank + 1)
    dist.all_reduce(tensor, op=dist.ReduceOp.SUM)
    expected = sum(range(1, world_size + 1))
    assert torch.allclose(tensor, torch.full_like(tensor, expected)), \
        f"Rank {global_rank}: expected {expected}, got {tensor[0].item()}"
    if global_rank == 0:
        print(f"NCCL all_reduce correctness OK: result={tensor[0].item()}")

    # Bandwidth test: 256M floats (1GB) x 10 iterations
    size = 256 * 1024 * 1024
    buf = torch.randn(size, device=f"cuda:{local_rank}")
    torch.cuda.synchronize()
    dist.barrier()

    start = time.time()
    for _ in range(10):
        dist.all_reduce(buf)
    torch.cuda.synchronize()
    elapsed = time.time() - start

    data_gb = size * 4 * 10 / 1e9
    algbw = data_gb / elapsed
    busbw = algbw * 2 * (world_size - 1) / world_size
    if global_rank == 0:
        print(f"AllReduce 1GB x10: {elapsed:.2f}s, algBW={algbw:.2f} GB/s, busBW={busbw:.2f} GB/s")
        print("PASS: NCCL multi-node test completed")

    dist.destroy_process_group()


if __name__ == "__main__":
    main()
