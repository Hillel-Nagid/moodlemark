#!/usr/bin/env bash
# Provisions a realistic local Moodle 4.5 for e2e-testing moodlemark:
# real Apache + mod_php, real MariaDB, real Moodle code from moodle.org,
# plus the local_quickatt plugin that serves short-TTL attendance links.
#
# Idempotent; requires sudo. Moodle ends up at http://localhost:9622
# with test students student1@example.com / student2@example.com
# (password: Passw0rd!) and the admin account admin / 'Admin-pass-123!'.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

PORT=9622
DB=quickatt_moodle
DBUSER=quickatt
DBPASS='quickatt-pass-123'
WWWROOT="http://localhost:$PORT"
MOODLE_HOME=/var/www/moodle
DATAROOT=/var/www/moodledata
ADMIN_USER=admin
ADMIN_PASS='Admin-pass-123!'
TARBALL=/tmp/moodle-4.5-latest.tgz

[ "$(id -u)" -eq 0 ] || SUDO=sudo

echo "==> Installing packages"
$SUDO apt-get update -q
$SUDO DEBIAN_FRONTEND=noninteractive apt-get install -y -q \
	php php-mysql php-xml php-mbstring php-curl php-zip php-gd php-intl php-soap \
	mariadb-server apache2 libapache2-mod-php8.3 > /tmp/moodlemark-apt.log 2>&1
$SUDO mkdir -p /run/lock
$SUDO mkdir -p /var/lock/apache2 && $SUDO chmod 755 /var/lock/apache2

echo "==> MariaDB"
$SUDO service mariadb start 2>/dev/null || $SUDO systemctl start mariadb 2>/dev/null || true
$SUDO service mariadb status >/dev/null 2>&1 || { echo "mariadb is not running" >&2; exit 1; }
$SUDO mysql -e "CREATE DATABASE IF NOT EXISTS $DB CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"
$SUDO mysql -e "CREATE USER IF NOT EXISTS '$DBUSER'@'localhost' IDENTIFIED BY '$DBPASS';"
$SUDO mysql -e "CREATE USER IF NOT EXISTS '$DBUSER'@'127.0.0.1' IDENTIFIED BY '$DBPASS';"
$SUDO mysql -e "GRANT ALL PRIVILEGES ON $DB.* TO '$DBUSER'@'localhost';"
$SUDO mysql -e "GRANT ALL PRIVILEGES ON $DB.* TO '$DBUSER'@'127.0.0.1';"
$SUDO mysql -e "FLUSH PRIVILEGES;"

echo "==> Moodle source"
if [ ! -d "$MOODLE_HOME" ]; then
	if [ ! -s "$TARBALL" ] || ! tar -tzf "$TARBALL" >/dev/null 2>&1; then
		echo "Downloading Moodle 4.5"
		curl -fsSL -o "$TARBALL" https://packaging.moodle.org/stable405/moodle-latest-405.tgz
	fi
	$SUDO mkdir -p /var/www
	$SUDO tar -C /var/www -xzf "$TARBALL"
	if [ ! -d /var/www/moodle ]; then
		echo "unexpected tarball layout: no /var/www/moodle" >&2
		exit 1
	fi
fi
$SUDO mkdir -p "$DATAROOT"
$SUDO chown -R www-data:www-data "$MOODLE_HOME" "$DATAROOT"

echo "==> Apache vhost on :$PORT"
$SUDO tee /etc/php/8.3/cli/conf.d/99-moodlemark.ini >/dev/null <<'EOF'
memory_limit = 256M
max_input_vars = 5000
EOF
$SUDO tee /etc/php/8.3/apache2/conf.d/99-moodlemark.ini >/dev/null <<'EOF'
memory_limit = 256M
max_input_vars = 5000
EOF
$SUDO tee /etc/apache2/sites-available/moodle.conf >/dev/null <<CONF
Listen $PORT
<VirtualHost *:$PORT>
	DocumentRoot $MOODLE_HOME
	<Directory $MOODLE_HOME>
		Options -Indexes +FollowSymLinks
		AllowOverride None
		Require all granted
		php_admin_value memory_limit 256M
		php_admin_value max_input_vars 5000
	</Directory>
	ErrorLog \${APACHE_LOG_DIR}/moodle-error.log
	CustomLog \${APACHE_LOG_DIR}/moodle-access.log combined
</VirtualHost>
CONF
$SUDO a2enmod php8.3 >/dev/null 2>&1 || true
$SUDO a2dismod mpm_event >/dev/null 2>&1 || true
$SUDO a2enmod mpm_prefork >/dev/null 2>&1 || true
$SUDO a2ensite moodle >/dev/null 2>&1 || true
$SUDO apache2ctl configtest
$SUDO service apache2 restart 2>/dev/null || $SUDO systemctl restart apache2

echo "==> Moodle CLI install"
if [ -f "$MOODLE_HOME/config.php" ]; then
	# Guard against config.php left behind by a failed install attempt.
	if ! $SUDO mysql -N -e "SELECT 1 FROM $DB.mdl_config LIMIT 1" >/dev/null 2>&1; then
		echo "incomplete install detected; re-running installer"
		$SUDO rm -f "$MOODLE_HOME/config.php"
	fi
fi
if [ ! -f "$MOODLE_HOME/config.php" ]; then
	cd "$MOODLE_HOME"
	$SUDO -u www-data php admin/cli/install.php \
		--wwwroot="$WWWROOT" --dataroot="$DATAROOT" \
		--dbtype=mariadb --dbhost=127.0.0.1 --dbport=3306 \
		--dbname="$DB" --dbuser="$DBUSER" --dbpass="$DBPASS" \
		--fullname="Test Moodle" --shortname="TestMoodle" --summary="Local e2e Moodle" \
		--adminuser="$ADMIN_USER" --adminpass="$ADMIN_PASS" --adminemail=admin@example.com \
		--non-interactive --agree-license
fi

echo "==> local_quickatt plugin"
$SUDO rm -rf "$MOODLE_HOME/local/quickatt"
$SUDO cp -r "$SCRIPT_DIR/plugin/local/quickatt" "$MOODLE_HOME/local/quickatt"
$SUDO chown -R www-data:www-data "$MOODLE_HOME/local/quickatt"
cd "$MOODLE_HOME"
$SUDO -u www-data php admin/cli/upgrade.php --non-interactive

echo "==> Test users"
for i in 1 2; do
	$SUDO -u www-data php local/quickatt/cli/create_user.php \
		--email="student$i@example.com" --password='Passw0rd!' --firstname="Stu$i" --lastname="Dent"
done

echo "==> Waiting for Moodle at $WWWROOT"
for _ in $(seq 1 60); do
	if curl -fsS "$WWWROOT/login/index.php" >/dev/null 2>&1; then
		echo "Moodle is up at $WWWROOT"
		exit 0
	fi
	sleep 2
done
echo "Moodle did not come up in time; check /var/log/apache2/moodle-error.log" >&2
exit 1
