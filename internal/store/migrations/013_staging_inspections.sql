CREATE TABLE staging_inspections (
    attempt_id INTEGER PRIMARY KEY REFERENCES run_attempts(id),
    core_version TEXT NOT NULL,
    plugin_count INTEGER NOT NULL CHECK (plugin_count >= 0),
    theme_count INTEGER NOT NULL CHECK (theme_count >= 0),
    git_head TEXT NOT NULL,
    git_branch TEXT NOT NULL,
    git_dirty INTEGER NOT NULL CHECK (git_dirty IN (0, 1)),
    git_detached INTEGER NOT NULL CHECK (git_detached IN (0, 1)),
    git_unborn INTEGER NOT NULL CHECK (git_unborn IN (0, 1)),
    git_upstream TEXT NOT NULL,
    git_ahead INTEGER NOT NULL CHECK (git_ahead >= 0),
    git_behind INTEGER NOT NULL CHECK (git_behind >= 0),
    git_has_counts INTEGER NOT NULL CHECK (git_has_counts IN (0, 1)),
    failure TEXT NOT NULL CHECK (failure IN ('', 'wordpress', 'git'))
) STRICT;
