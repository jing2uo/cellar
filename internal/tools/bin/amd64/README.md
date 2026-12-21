`make tools` (which `make cli` and `make gui` run) puts 7-Zip and cabextract
for amd64 into this directory (scripts/tools.sh), gzipped, with their licences;
cellar embeds them. Without them cellar builds and runs, and uses the
system's 7-Zip and cabextract.
