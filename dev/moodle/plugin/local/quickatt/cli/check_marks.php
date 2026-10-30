<?php
// Ground-truth inspection of marks for a session token.
define('CLI_SCRIPT', true);

require(__DIR__ . '/../../../config.php');
require_once($CFG->libdir . '/clilib.php');

list($options, $unrecognized) = cli_get_params([
    'token' => null,
    'help'  => false,
], ['h' => 'help']);

if ($options['help'] || empty($options['token'])) {
    echo "Usage: php check_marks.php --token=...\n";
    exit(1);
}

$session = $DB->get_record('quickatt_sessions', ['token' => $options['token']]);
if (!$session) {
    echo "NO_SESSION\n";
    exit(1);
}

echo "SESSION mode={$session->mode} expires={$session->expiresat} now=" . time() . "\n";

$marks = $DB->get_records_sql(
    "SELECT m.status, m.timemarked, u.email
       FROM {quickatt_marks} m
       JOIN {user} u ON u.id = m.userid
      WHERE m.sessionid = ?
      ORDER BY m.id", [$session->id]);

foreach ($marks as $mark) {
    echo "MARK {$mark->email} {$mark->status} {$mark->timemarked}\n";
}
echo "COUNT " . count($marks) . "\n";
