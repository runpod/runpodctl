## runpodctl global-volume download

download a file or folder from a global volume

### Synopsis

download a file or folder from a global volume.

remote-path is a folder when it ends in "/" or has files under it. local-path
defaults to the remote name; a file downloaded into an existing local folder
keeps its name. local files with the remote size that are not older than the
remote copy are skipped. use "/" as remote-path to download the whole volume.

needs only your runpod api key: the cli gets a short-lived s3 session token for
the volume and renews it before it expires.

transfers resume: if one stops (network drop, ctrl-c, crash), run the same
command again. finished files are skipped, a large upload continues from its
uploaded parts, and a large download continues from its finished chunks.
--force sends every file again, for same-size edits the time check misses.

```
runpodctl global-volume download <volume-id> <remote-path> [local-path] [flags]
```

### Examples

```
  runpodctl global-volume download abc123 models/model.safetensors
  runpodctl global-volume download abc123 outputs/ ./outputs
```

### Options

```
      --concurrency int   parallel requests (1-64) (default 4)
      --force             transfer every file, even ones the size and time check calls unchanged
  -h, --help              help for download
```

### Options inherited from parent commands

```
  -o, --output string   output format (json, yaml) (default "json")
```

### SEE ALSO

* [runpodctl global-volume](runpodctl_global-volume.md)	 - manage global volumes

