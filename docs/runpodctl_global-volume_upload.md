## runpodctl global-volume upload

upload a file or folder to a global volume

### Synopsis

upload a file or folder to a global volume.

remote-path defaults to the local name. a file uploaded to a remote path ending
in "/" keeps its name inside that folder; a folder's contents land under
remote-path. files whose remote copy has the same size and is not older are
skipped.

needs only your runpod api key: the cli gets a short-lived s3 session token for
the volume and renews it before it expires.

transfers resume: if one stops (network drop, ctrl-c, crash), run the same
command again. finished files are skipped, a large upload continues from its
uploaded parts, and a large download continues from its finished chunks.
--force sends every file again, for same-size edits the time check misses.

```
runpodctl global-volume upload <volume-id> <local-path> [remote-path] [flags]
```

### Examples

```
  runpodctl global-volume upload abc123 ./model.safetensors models/
  runpodctl global-volume upload abc123 ./dataset datasets/dataset
```

### Options

```
      --concurrency int   parallel requests (1-64) (default 4)
      --force             transfer every file, even ones the size and time check calls unchanged
  -h, --help              help for upload
```

### Options inherited from parent commands

```
  -o, --output string   output format (json, yaml) (default "json")
```

### SEE ALSO

* [runpodctl global-volume](runpodctl_global-volume.md)	 - manage global volumes

