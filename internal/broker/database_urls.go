// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (e Engine) rewriteCandidateURLs(ctx context.Context, site Site, candidate WordPressDatabase, observed databaseInspection) error {
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	options := databaseCopyMount(candidate.Socket)
	for _, name := range []string{"wp-admin", "wp-includes", "wp-load.php", "wp-settings.php"} {
		path := filepath.Join(site.Host, name)
		info, err := os.Lstat(path)
		if err != nil || (strings.HasSuffix(name, ".php") && !info.Mode().IsRegular()) ||
			(!strings.HasSuffix(name, ".php") && !info.IsDir()) {
			return errors.New("staging WordPress core is required for candidate URL rewriting")
		}
		options = append(options, "--mount", "type=bind,source="+path+",target=/wpm-core-"+name+",readonly,bind-nonrecursive")
	}
	password, err := readPrivateCredential(candidate.PasswordFile, 32)
	if err != nil {
		return err
	}
	defer clear(password)
	input, err := json.Marshal([]any{candidate.Name, candidate.User, password, candidate.TablePrefix,
		observed.Home, observed.SiteURL, candidate.HomeURL, candidate.SiteURL})
	if err != nil {
		return err
	}
	defer clear(input)
	_, err = e.runWordPressRuntime(ctx, site.WPCLIImage, 64, bytes.NewReader(input), options, "php", "-r", databaseRewriteScript)
	return err
}

const databaseRewriteScript = `
[$database, $username, $secret, $prefix, $oldHome, $oldSite, $home, $site] =
    json_decode(stream_get_contents(STDIN), true, 4, JSON_THROW_ON_ERROR);
$root = "/tmp/wpm-wordpress";
umask(0077);
if (!mkdir($root) || !mkdir($root . "/wp-content")) {
    exit(2);
}
foreach (["wp-admin", "wp-includes", "wp-load.php", "wp-settings.php"] as $name) {
    if (!symlink("/wpm-core-" . $name, $root . "/" . $name)) {
        exit(2);
    }
}
$password = base64_decode($secret, true);
$config = "<?php\n";
foreach (["DB_NAME" => $database, "DB_USER" => $username, "DB_PASSWORD" => $password,
    "DB_HOST" => "localhost:/wordpress-db.sock", "DB_CHARSET" => "utf8mb4", "DB_COLLATE" => "",
    "WP_ENVIRONMENT_TYPE" => "staging", "DISABLE_WP_CRON" => true, "WP_CACHE" => false] as $key => $value) {
    $config .= "define(" . var_export($key, true) . "," . var_export($value, true) . ");\n";
}
$config .= '$table_prefix = ' . var_export($prefix, true) . ";\n";
$config .= "define('ABSPATH', __DIR__ . '/');\nrequire_once ABSPATH . 'wp-settings.php';\n";
if (file_put_contents($root . "/wp-config.php", $config) === false) {
    exit(2);
}
$cli = ["wp", "--path=" . $root, "--skip-packages", "--skip-plugins", "--skip-themes"];
function run_cli($command) {
    $child = proc_open($command, [0 => ["file", "/dev/null", "r"], 1 => ["file", "/dev/null", "w"], 2 => ["file", "/dev/null", "w"]], $pipes);
    if (!is_resource($child) || proc_close($child) !== 0) {
        exit(2);
    }
}
$replacements = [rtrim($oldSite, "/") => rtrim($site, "/")];
$replacements[rtrim($oldHome, "/")] = rtrim($home, "/");
uksort($replacements, static fn($a, $b) => strlen($b) <=> strlen($a));
function rewrite_url($cli, $pattern, $replacement) {
    $replacement = str_replace(["\\", "$"], ["\\\\", "\\$"], $replacement);
    run_cli(array_merge($cli, ["search-replace", $pattern, $replacement, "--regex",
        "--all-tables-with-prefix", "--precise", "--skip-columns=guid", "--format=count"]));
}
function json_slashes($url) {
    return str_replace("/", "\\/", $url);
}
$temporary = [];
foreach ($replacements as $from => $to) {
    $marker = "https://wpm-" . bin2hex(random_bytes(16)) . ".invalid";
    foreach ([[$from, $marker, $to], [json_slashes($from), json_slashes($marker), json_slashes($to)]] as [$variant, $placeholder, $destination]) {
        $pattern = '(?<![A-Za-z0-9+.-])' . preg_quote($variant) . '(?![A-Za-z0-9._~:%+-])';
        rewrite_url($cli, $pattern, $placeholder);
        $temporary[$placeholder] = $destination;
    }
}
foreach ($temporary as $from => $to) {
    rewrite_url($cli, preg_quote($from), $to);
}
run_cli(array_merge($cli, ["option", "update", "home", $home]));
run_cli(array_merge($cli, ["option", "update", "siteurl", $site]));
`
