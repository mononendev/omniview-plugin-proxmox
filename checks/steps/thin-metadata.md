# An LVM thin pool's metadata is nearly full

1. Read the pool. This changes nothing: `lvs -a -o lv_name,vg_name,lv_size,data_percent,metadata_percent`.
2. Grow the metadata while the volume group has free space: `lvextend --poolmetadatasize +1G <vg>/<pool>`. `vgs` shows the free space.
3. Free space in the pool too: deleted data is given back only after `fstrim` in the guests (with discard enabled on their disks).

**Warning:** a thin pool whose metadata is full turns read-only, and its volumes can be damaged. Act before it is full; do not wait for 100 percent.
