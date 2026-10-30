<?php
// This file is part of the local_quickatt plugin, used to e2e-test the
// moodlemark attendance service against a realistic Moodle instance.
defined('MOODLE_INTERNAL') || die();

$plugin->component = 'local_quickatt';
$plugin->version = 2026103000;
$plugin->requires = 2022112800; // Moodle 4.1+.
$plugin->maturity = MATURITY_STABLE;
$plugin->release = '1.0.0';
