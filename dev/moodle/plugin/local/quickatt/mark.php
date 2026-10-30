<?php
// Serves short-TTL attendance links. Opening the link with a valid session
// marks the student present (auto mode); manual mode renders a form with
// status buttons that must be submitted, mirroring the core mod_attendance
// self-marking flow.
require_once(__DIR__ . '/../../config.php');

require_login();

$token = required_param('token', PARAM_ALPHANUMEXT);

$PAGE->set_url('/local/quickatt/mark.php', ['token' => $token]);
$PAGE->set_context(context_system::instance());
$PAGE->set_title(get_string('pluginname', 'local_quickatt'));

$session = $DB->get_record('quickatt_sessions', ['token' => $token]);

echo $OUTPUT->header();

if (!$session) {
    echo html_writer::tag('p', 'Invalid attendance link.', ['class' => 'quickatt-invalid']);
} else if (time() > $session->expiresat) {
    echo html_writer::tag('p',
        'This attendance window has timed out and is no longer accepting responses.',
        ['class' => 'quickatt-timeout']);
} else if ($DB->record_exists('quickatt_marks', ['sessionid' => $session->id, 'userid' => $USER->id])) {
    echo html_writer::tag('p',
        'Your attendance has already been recorded. No further action is needed.',
        ['class' => 'quickatt-success']);
} else if ($_SERVER['REQUEST_METHOD'] === 'POST' && confirm_sesskey()) {
    $status = required_param('status', PARAM_ALPHANUMEXT);
    quickatt_mark($session, $USER->id, $status);
    echo html_writer::tag('p', "Your attendance has been recorded successfully. Status: {$status}.",
        ['class' => 'quickatt-success']);
} else if ($session->mode === 'auto') {
    quickatt_mark($session, $USER->id, 'present');
    echo html_writer::tag('p', 'Your attendance has been recorded successfully. Status: present.',
        ['class' => 'quickatt-success']);
} else {
    // Manual mode: render a form with status buttons like core attendance.
    echo html_writer::tag('p', 'The attendance window is open. Please submit your attendance.');
    echo html_writer::start_tag('form', ['method' => 'post', 'action' => '', 'id' => 'quickatt-form']);
    echo html_writer::empty_tag('input', ['type' => 'hidden', 'name' => 'token', 'value' => $token]);
    echo html_writer::empty_tag('input', ['type' => 'hidden', 'name' => 'sesskey', 'value' => sesskey()]);
    echo html_writer::tag('p',
        html_writer::empty_tag('input', ['type' => 'radio', 'name' => 'status', 'value' => 'present', 'checked' => 'checked']) . ' Present');
    echo html_writer::tag('p',
        html_writer::empty_tag('input', ['type' => 'radio', 'name' => 'status', 'value' => 'late']) . ' Late');
    echo html_writer::tag('button', 'Submit attendance', ['type' => 'submit', 'name' => 'submit', 'value' => 'submit']);
    echo html_writer::end_tag('form');
}

echo $OUTPUT->footer();

/**
 * Insert a mark for the user, tolerating a race with a concurrent request
 * (the unique (sessionid, userid) key is the real guard).
 */
function quickatt_mark(stdClass $session, int $userid, string $status): void {
    global $DB;
    $mark = (object) [
        'sessionid' => $session->id,
        'userid'    => $userid,
        'status'    => $status,
        'timemarked' => time(),
    ];
    try {
        $DB->insert_record('quickatt_marks', $mark);
    } catch (dml_exception $e) {
        // Concurrent duplicate: already marked, nothing to do.
    }
}
