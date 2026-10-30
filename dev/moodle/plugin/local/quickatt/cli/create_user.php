<?php
// Creates a test student user. Idempotent: prints EXISTS when the user
// already exists.
define('CLI_SCRIPT', true);

require(__DIR__ . '/../../../config.php');
require_once($CFG->libdir . '/clilib.php');
require_once($CFG->dirroot . '/user/lib.php');

list($options, $unrecognized) = cli_get_params([
    'email'     => null,
    'password'  => null,
    'username'  => null,
    'firstname' => 'Stu',
    'lastname'  => 'Dent',
    'help'      => false,
], ['h' => 'help']);

if ($options['help'] || empty($options['email']) || empty($options['password'])) {
    echo "Usage: php create_user.php --email=... --password=... [--username=...] [--firstname=...] [--lastname=...]\n";
    exit((empty($options['email']) || empty($options['password'])) ? 1 : 0);
}

$username = strtolower($options['username'] ?? $options['email']);

if ($DB->record_exists('user', ['username' => $username])) {
    echo "EXISTS {$username}\n";
    exit(0);
}

$email = strtolower($options['email']);
if (!validate_email($email)) {
    cli_error('Invalid email address');
}

$user = new stdClass();
$user->username    = $username;
$user->password    = $options['password'];
$user->email       = $email;
$user->firstname   = $options['firstname'];
$user->lastname    = $options['lastname'];
$user->auth        = 'manual';
$user->confirmed   = 1;
$user->mnethostid  = $CFG->mnet_localhost ?? 1;
$user->emailstop   = 0;

$id = user_create_user($user, true, false);

echo "CREATED {$username} {$id}\n";
