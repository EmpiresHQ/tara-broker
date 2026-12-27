# Tara on macOS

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

2. **Start at login.** If Tara already starts at login, preserve and restore
   that existing registration: the trial below removes the LaunchAgent plist and
   resets the remembered flag. Save a copy first and write down the printed
   backup path:

   ```sh
   BACKUP_DIR="$(mktemp -d)"
   [ ! -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist ] || cp ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist "$BACKUP_DIR/launchagent.plist"
   defaults export com.empireshq.tara "$BACKUP_DIR/tara.plist" 2>/dev/null || true
   printf 'Backup directory: %s\n' "$BACKUP_DIR"
   ```

   First register from the build folder:

   ```sh
   rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
   open macos/.build/app/Tara.app
   sleep 1
   cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   ```

   Look for `RunAtLoad` true and `ProgramArguments` naming the absolute path of
   `macos/.build/app/Tara.app`. Quit Tara, log out and log in. Look for the Tara
   menu bar icon, or run `pgrep -x Tara` and check that it prints a process id.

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
   rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
   open "$TRIAL/Cellar/tara-broker/0.0.1/Tara.app"
   sleep 1
   cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   ```

   Look for `ProgramArguments` naming `$TRIAL/opt/tara-broker/Tara.app`, not the
   Cellar path. Quit Tara, log out and log in. Again look for the menu bar icon
   or run `pgrep -x Tara`.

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
open /absolute/path/to/Tara.app
sleep 1
cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
```

The next launch writes the plist again because the remembered flag is gone. If
no plist appears, Tara was still running during the reset or the path was not
the installed `.app` bundle.

## Clean up after the trial

Quit Tara from its menu bar icon first. Set `TRIAL` to the path you wrote down
from the Homebrew-prefix trial, or leave it empty if you skipped that trial:

```sh
launchctl bootout gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
TRIAL="/path/printed-for-the-trial"
[ -z "$TRIAL" ] || rm -rf "$TRIAL"
rm -rf macos/.build/app
rm -f "$HOME/Library/Application Support/Tara/instance.lock"
```

If you backed up an existing registration before the trial, restore it now. Set
`BACKUP_DIR` to the path you wrote down:

```sh
BACKUP_DIR="/path/printed-for-the-backup"
if [ -n "$BACKUP_DIR" ] && [ -d "$BACKUP_DIR" ]; then
    [ ! -f "$BACKUP_DIR/launchagent.plist" ] || cp "$BACKUP_DIR/launchagent.plist" ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
    [ ! -f "$BACKUP_DIR/tara.plist" ] || defaults import com.empireshq.tara "$BACKUP_DIR/tara.plist"
    rm -rf "$BACKUP_DIR"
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
