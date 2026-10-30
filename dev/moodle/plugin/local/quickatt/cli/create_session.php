<?php
// Creates an attendance session and prints a short-TTL link to stdout.
define('CLI_SCRIPT', true);

require(__DIR__ . '/../../../config.php');
require_once($CFG->libdir . '/clilib.php');

list($options, $unrecognized) = cli_get_params([
    'ttl'      => 15,
    'mode'     => 'auto',
    'url-base' => null,
    'help'     => false,
], ['h' => 'help']);

if ($options['help']) {
    echo "Usage: php create_session.php [--ttl=15] [--mode=auto|manual] [--url-base=http://host:port]\n";
    exit(0);
}

$ttl  = max(1, (int)$options['ttl']);
$mode = ($options['mode'] === 'manual') ? 'manual' : 'auto';
$base = $options['url-base'] ?? $CFG->wwwroot;

$record = new stdClass();
$record->token       = random_string(32);
$record->mode        = $mode;
$record->ttl         = $ttl;
$record->timecreated = time();
$record->expiresat   = time() + $ttl;

$DB->insert_record('quickatt_sessions', $record);

echo rtrim($base, '/') . '/local/quickatt/mark.php?token=' . $record->token . "\n";
