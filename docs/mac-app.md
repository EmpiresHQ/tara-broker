# Tara on macOS

Tara is the menu bar app for tara-broker. It ships in the same Homebrew
formula as the broker. It is a thin view: sessions, tokens, contacts, booking,
permissions and settings stay in the broker and the dashboard. Closing Tara or
removing the app does not affect the broker or its data.

Tara.app has an ad-hoc signature, no Apple Developer ID and no Apple
notarization. macOS therefore cannot verify who built it, and it may warn or
refuse to open the app as an unidentified developer, whether it came from
Homebrew or another installation method. If you trust the installed copy (the
one Homebrew installed or the release archive from this repository), allow it
in System Settings > Privacy & Security > Open Anyway.

The app is designed and tested for Apple silicon with macOS 26. Other macOS
versions are not tested. There is no build for Intel Macs since v0.4.0.

## Open the app the first time

Install the broker with Homebrew as in the README, then open Tara once:

```sh
brew tap EmpiresHQ/tara-broker https://github.com/EmpiresHQ/tara-broker
brew install tara-broker
brew services start tara-broker
open "$(brew --prefix)/opt/tara-broker/Tara.app"
```

The app has no Dock icon, only a menu bar icon. It shows one of three states:

- check mark: all fine;
- exclamation mark: a login ended;
- cross: the broker is not running.

The same state is in the icon's tooltip. On a MacBook with a notch and a
crowded menu bar, macOS may hide the icon. Make room in the menu bar if you
cannot see it.

## What the panel shows

Click the menu bar icon to open the panel. When the broker is running, the
panel shows one row for each service that is not disabled. Each row has a green
dot when the service is connected, the service name, and its state:

- `connected until HH:mm` or `connected`
- `reconnecting`
- `login in progress`
- `login ended`
- `not connected`

A service whose login ended or that was never connected has a `Log in` button
when it offers a QR code or a comparison code; otherwise it has an `Open
dashboard` button. `login ended` means the login is expired, unsettled or
unreadable; a service that was never connected is not an ended login.

The panel also has `Open dashboard`, `Restart broker` and `Quit`. `Open
dashboard` opens the dashboard in the browser. `Quit` closes Tara; the broker
keeps running.

## Log in

Click `Log in` on a service row. The panel shows the prompt the service offers:

- a QR code: scan the code with the Smart-ID app and confirm on your phone;
- a comparison code: check that the code in the panel matches the code on your
  phone.

If the service needs a browser or a login the app cannot show, the panel says
`This login has to be finished on the dashboard.` and has an `Open dashboard`
button.

`Cancel` stops the attempt. Closing the panel or quitting Tara also cancels an
unfinished login. The device link, QR code and control code are login secrets;
the app keeps them in memory only and clears them when the panel closes or the
attempt ends.

If a login fails, the panel shows the message and buttons `Login details`
(opens the dashboard's Login details page) and `Dismiss`.

## Notifications

The first time the app runs from its bundle, macOS asks for permission to show
notifications. The app sends:

- one notification for all logins that ended together, for example
  `Login ended: Terviseportaal, eesti.ee`. A login ended is notified once until
  that service is connected again. A portal never connected is not notified;
- one notification for a new version, `New version available: <version>`.

Clicking a notification opens the panel. If notifications are off, the panel
shows `Notifications are not allowed. Allow them in System Settings >
Notifications > Tara.` and an `Open Notification Settings` button. You can also
allow them in System Settings > Notifications > Tara.

## Update

The app and the broker have one version and are updated together through
Homebrew. When the broker reports a newer release, the panel shows `Version
<version> is available` and an `Update` button.

`Update` runs `brew update`, `brew upgrade tara-broker`, checks the installed
version, restarts the broker, refreshes the assistant skills with `tara-brokerd
agents install -skills-only`, then opens the new Tara and quits the old one. An
update never copies or resets the database.

If Homebrew does not have the release yet, the panel says `Homebrew does not
have the release yet (installed version <version>).` and offers `Retry`. If a
step fails, the panel shows the step and the error and offers `Retry`. A
failure before the new version is installed leaves the old version working. An
unfinished update is remembered after the app is closed and reopened. If the
broker does not start after the new version is installed, the panel says so
and offers `Retry`. There is no automatic downgrade, database copy or second
installed version.

If no supported assistant is found on the Mac, the skills step is skipped with
a short note and the update still succeeds. A skill that cannot be written is
an error.

`Restart broker` runs `brew services restart tara-broker`. If Homebrew is not
found or the restart fails, the panel shows the error.

## Start at login

The first time Tara opens from its app bundle, it writes
`~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist` so that it starts
after you log in. The plist runs
`<Homebrew prefix>/opt/tara-broker/Tara.app/Contents/MacOS/Tara` at login and
uses bundle id `com.empireshq.tara`, so System Settings shows it as Tara. The
app remembers this first registration with `tara.startAtLoginRegistered` in
its UserDefaults domain.

To turn start at login off, switch Tara off in System Settings > General >
Login Items & Extensions, or run the commands under Remove the LaunchAgent
below. It stays off after reopening and after updates: if the plist is removed
the app does not write it again, and if the plist is marked disabled the app
keeps that mark when it updates the path. To turn it on again, follow Turn
start at login on again below.

## Remove the app

Tara has no uninstall button. Quit it from the panel, remove the start-at-login
item as above, and remove its notification permission in System Settings >
Notifications > Tara if you want that gone too.

The app is a bundle installed by the Homebrew formula. To remove only the app
and leave the broker running:

```sh
rm -rf "$(brew --prefix)/opt/tara-broker/Tara.app"
```

The broker and its data are not touched; a later `brew upgrade` or `brew
reinstall tara-broker` installs Tara.app again. The app also keeps
`~/Library/Application Support/Tara/instance.lock` so that only one copy runs
at a time. Deleting the app's preferences with `defaults delete
com.empireshq.tara` (while Tara is not running) also clears
`tara.startAtLoginRegistered`; the next time Tara opens it records the first
registration and writes the start-at-login plist again. Keep that preference
if you want a removed LaunchAgent to stay absent after future launches.

To remove both the app and the broker, stop the service and uninstall the
formula:

```sh
brew services stop tara-broker
brew uninstall tara-broker
```

That removes `Tara.app` and `tara-brokerd`. The broker's state directory
`~/.local/state/tara-brokerd` is kept; delete it if you also want the stored
sessions, tokens and contacts gone.

## To try by hand

Run these from the repository root and quit any running Tara first (menu bar icon,
then Quit).

1. **Notification from the ad-hoc signed app.** Build, show the test notification,
   then rebuild with another version and show it again:

   ```sh
   (cd macos && sh scripts/make-app.sh v0.0.1)
   open -W -n macos/.build/app/Tara.app --args --test-notification
   ```

   Look for the permission alert for Tara (only the first time) and then one
   notification titled `Tara` with the text `Tara test notification` in the
   top-right corner or Notification Centre. If the alert does not appear, check
   System Settings > Notifications > Tara. Then rebuild and run again:

   ```sh
   (cd macos && sh scripts/make-app.sh v0.0.2)
   open -W -n macos/.build/app/Tara.app --args --test-notification
   ```

   Look for the same notification again and for the permission still being
   allowed in System Settings > Notifications > Tara, without a new prompt.

   Write down: notification shown: ____; permission kept after rebuild: ____.

2. **Start at login.** The trial below removes the LaunchAgent plist and resets
   the remembered flag. Save both first, whether or not the plist exists, and
   write down the printed backup path. Set `BACKUP_DIR` in each later block to
   that path, because logging out closes Terminal and drops shell variables. Do
   not continue if the backup fails:

   ```sh
   backup_start_at_login() {
       BACKUP_DIR="$(mktemp -d)" || return 1
       local plist="$HOME/Library/LaunchAgents/com.empireshq.tara.launchagent.plist"
       if [ -f "$plist" ]; then
           cp "$plist" "$BACKUP_DIR/launchagent.plist" || return 1
       else
           touch "$BACKUP_DIR/no-launchagent" || return 1
       fi
       local value
       if value="$(defaults read com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null)"; then
           case "$value" in
               0|1|true|TRUE|false|FALSE|yes|YES|no|NO)
                   printf '%s\n' "$value" > "$BACKUP_DIR/startAtLoginRegistered" || return 1 ;;
               *)
                   echo "Backup failed: unexpected start-at-login flag." >&2
                   return 1 ;;
           esac
       else
           local read_status=$?
           if [ "$read_status" -eq 1 ]; then
               touch "$BACKUP_DIR/no-startAtLoginRegistered" || return 1
           else
               echo "Backup failed: reading the start-at-login flag exited $read_status." >&2
               return 1
           fi
       fi
       touch "$BACKUP_DIR/ready" || return 1
       printf 'Backup directory: %s\n' "$BACKUP_DIR"
   }
   backup_start_at_login || echo "Backup failed; stop here." >&2
   ```

   First register from the build folder:

   ```sh
   BACKUP_DIR="/path/printed-for-the-backup"
   if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
       rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
       defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
       open macos/.build/app/Tara.app
       sleep 1
       cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   else
       echo "Backup missing; stop here." >&2
   fi
   ```

   Look for `RunAtLoad` true, `ProgramArguments` naming
   `macos/.build/app/Tara.app/Contents/MacOS/Tara`, and
   `AssociatedBundleIdentifiers` containing `com.empireshq.tara`. Quit Tara, log
   out and log in. Look for the Tara menu bar icon, or run `pgrep -x Tara` and
   check that it prints a process id. In System Settings > General > Login Items
   & Extensions, look for Tara, not `open`.

   Quit Tara, then copy the app under the Homebrew prefix in the Cellar layout.
   The trial gets its own new directory; write down the printed trial path so
   cleanup after logging back in removes only that directory:

   ```sh
   BREW_PREFIX="$(brew --prefix)" && test -n "$BREW_PREFIX" && test -d "$BREW_PREFIX" && \
   TRIAL="$(mktemp -d "$BREW_PREFIX/tara-trial.XXXXXX")" && \
   mkdir -p "$TRIAL/Cellar/tara-broker/0.0.1" "$TRIAL/opt" && \
   cp -R macos/.build/app/Tara.app "$TRIAL/Cellar/tara-broker/0.0.1/Tara.app" && \
   ln -s "$TRIAL/Cellar/tara-broker/0.0.1" "$TRIAL/opt/tara-broker" && \
   printf 'Trial directory: %s\n' "$TRIAL"
   ```

   Reset the registration, then register from the new trial copy:

   ```sh
   BACKUP_DIR="/path/printed-for-the-backup"
   if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
       rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
       defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
       open "$TRIAL/Cellar/tara-broker/0.0.1/Tara.app"
       sleep 1
       cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   else
       echo "Backup missing; stop here." >&2
   fi
   ```

   Look for `ProgramArguments` naming
   `$TRIAL/opt/tara-broker/Tara.app/Contents/MacOS/Tara`, not the Cellar path,
   and `AssociatedBundleIdentifiers` containing `com.empireshq.tara`. Quit Tara,
   log out and log in. Again look for the menu bar icon or run `pgrep -x Tara`,
   and check that System Settings > General > Login Items & Extensions shows
   Tara.

   Write down: started after login from the build copy: ____; started after login
   from the Homebrew-prefix copy: ____; trial directory: ____.

## Remove the LaunchAgent

```sh
launchctl bootout gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
```

Opening or updating Tara after this keeps start at login off, because the app
remembers its first registration in UserDefaults.

## Turn start at login on again

Quit Tara from its menu bar icon first. If you disabled it in System Settings,
enable it there again, or run the `launchctl enable` line below. Reset the
remembered flag, remove any old plist, then open the installed app once and
check that the plist was recreated:

```sh
launchctl enable gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
open "$(brew --prefix)/opt/tara-broker/Tara.app"
sleep 1
cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
```

The next launch writes the plist again because the remembered flag is gone. If
no plist appears, Tara was still running during the reset or the path was not
the installed `.app` bundle. If you built Tara from source, use the absolute
path of that `.app` bundle in the `open` line instead.

## Clean up after the trial

Quit Tara from its menu bar icon first. Set `TRIAL` to the path you wrote down
from the Homebrew-prefix trial, or leave it empty if you skipped that trial.
This removes the trial registration and leaves the backup in place for the next
step:

```sh
BACKUP_DIR="/path/printed-for-the-backup"
if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
    launchctl bootout gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
    rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
    defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
    TRIAL="/path/printed-for-the-trial"
    [ -z "$TRIAL" ] || rm -rf "$TRIAL"
    rm -rf macos/.build/app
    rm -f "$HOME/Library/Application Support/Tara/instance.lock"
else
    echo "Backup missing; stop here." >&2
fi
```

Restore the start-at-login state from the backup. Set `BACKUP_DIR` to the path
you wrote down. If no plist existed before the trial, it stays absent. The
backup directory is deleted only after every restore command succeeded; if a
restore fails, its path is printed and the backup is kept:

```sh
BACKUP_DIR="/path/printed-for-the-backup"
PLIST="$HOME/Library/LaunchAgents/com.empireshq.tara.launchagent.plist"
if [ -n "$BACKUP_DIR" ] && [ -d "$BACKUP_DIR" ]; then
    restore_ok=1
    if [ ! -f "$BACKUP_DIR/ready" ]; then
        echo "Backup is not ready; kept at $BACKUP_DIR" >&2
        restore_ok=0
    fi
    plist_state=""
    if [ "$restore_ok" -eq 1 ]; then
        if [ -f "$BACKUP_DIR/launchagent.plist" ] && [ ! -f "$BACKUP_DIR/no-launchagent" ]; then
            plist_state="present"
        elif [ -f "$BACKUP_DIR/no-launchagent" ] && [ ! -f "$BACKUP_DIR/launchagent.plist" ]; then
            plist_state="absent"
        else
            echo "Backup has no valid launch agent state." >&2
            restore_ok=0
        fi
    fi
    flag_state=""
    if [ "$restore_ok" -eq 1 ]; then
        if [ -f "$BACKUP_DIR/startAtLoginRegistered" ] && [ ! -f "$BACKUP_DIR/no-startAtLoginRegistered" ]; then
            if flag_value="$(cat "$BACKUP_DIR/startAtLoginRegistered")"; then
                case "$flag_value" in
                    1|true|TRUE|yes|YES) flag_state="true" ;;
                    0|false|FALSE|no|NO) flag_state="false" ;;
                    *) echo "Backup flag is invalid." >&2; restore_ok=0 ;;
                esac
            else
                echo "Could not read the saved start-at-login flag." >&2
                restore_ok=0
            fi
        elif [ -f "$BACKUP_DIR/no-startAtLoginRegistered" ] && [ ! -f "$BACKUP_DIR/startAtLoginRegistered" ]; then
            flag_state="absent"
        else
            echo "Backup has no valid start-at-login flag state." >&2
            restore_ok=0
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        if [ "$plist_state" = "present" ]; then
            cp "$BACKUP_DIR/launchagent.plist" "$PLIST" || restore_ok=0
        else
            rm -f "$PLIST" || restore_ok=0
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        if [ "$flag_state" = "true" ] || [ "$flag_state" = "false" ]; then
            defaults write com.empireshq.tara tara.startAtLoginRegistered -bool "$flag_state" || restore_ok=0
        elif defaults read com.empireshq.tara tara.startAtLoginRegistered >/dev/null 2>&1; then
            defaults delete com.empireshq.tara tara.startAtLoginRegistered || restore_ok=0
        else
            read_status=$?
            if [ "$read_status" -ne 1 ]; then
                echo "Could not read the start-at-login flag (exit $read_status)." >&2
                restore_ok=0
            fi
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        rm -rf "$BACKUP_DIR"
    else
        echo "Restore failed; backup kept at $BACKUP_DIR" >&2
    fi
else
    echo "Backup directory not found: $BACKUP_DIR" >&2
fi
```

Remove the notification permission in System Settings > Notifications > Tara if
you want that cleaned up too.

## Notes

Tara.app is ad-hoc signed and not notarized. The bundle id is
`com.empireshq.tara`, the LaunchAgent label is
`com.empireshq.tara.launchagent`, and the start-at-login flag is
`tara.startAtLoginRegistered` in the app's UserDefaults domain. Only one copy
runs at a time, guarded by `~/Library/Application Support/Tara/instance.lock`.
