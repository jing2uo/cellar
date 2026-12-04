`make helper` (which `make cli` and `make gui` run) builds gtkdialog for
amd64 into this directory as cellar-dialog.gz, which cellar embeds. Without it
cellar builds and runs, with no progress window (dialog.ErrNoHelper).
