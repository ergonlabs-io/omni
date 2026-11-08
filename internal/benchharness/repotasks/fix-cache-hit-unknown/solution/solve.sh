#!/bin/bash
perl -0pi -e 's/\tvar read, write, fresh int64\n/\tif t.CacheRead == nil && t.CacheWrite == nil {\n\t\treturn nil\n\t}\n\tvar read, write, fresh int64\n/' /app/cachehit.go
