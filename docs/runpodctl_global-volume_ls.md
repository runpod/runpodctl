## runpodctl global-volume ls

list files on a global volume

### Synopsis

list the files and folders directly under a path on a global volume, or with
--recursive every file under it. path defaults to the volume root. a folder's
path ends in "/" and its size and modifiedAt are null.

```
runpodctl global-volume ls <volume-id> [path] [flags]
```

### Examples

```
  runpodctl global-volume ls abc123
  runpodctl global-volume ls abc123 models/ --recursive
```

### Options

```
  -h, --help        help for ls
      --recursive   list every file under path
```

### Options inherited from parent commands

```
  -o, --output string   output format (json, yaml) (default "json")
```

### SEE ALSO

* [runpodctl global-volume](runpodctl_global-volume.md)	 - manage global volumes

