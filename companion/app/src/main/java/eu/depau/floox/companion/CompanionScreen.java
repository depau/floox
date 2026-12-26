package eu.depau.floox.companion;

import android.content.Context;
import android.graphics.Color;
import android.graphics.Rect;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.text.Editable;
import android.text.InputFilter;
import android.text.InputType;
import android.text.TextWatcher;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.util.Locale;

/** The Companion mockups, in native Views. All sizes are dp; text still follows font scaling. */
final class CompanionScreen extends LinearLayout {
    enum Page { PAIR, HTTP, PROGRESS, PAIRED, FROZEN, UNREACHABLE, CODE, ONYX, REPLACE, MOVE, NOTES, UNPAIR, ERROR }

    static final class Data {
        Page page = Page.PAIR;
        String server = "", code = "", accountName, accountEmail, tablet = "", checked = "Not checked yet", error;
        boolean canUnpair, storageAccess = true, interrupted, unpairing, stopping;
        int progress;
        /** The pairing or the paired tablet's operation under way also moves notes. */
        boolean moving;
        /** The tablet is paired already: the notes question comes from the status page. */
        boolean paired;
        /** The server a new pairing would replace, and whether it is the same one with another user. */
        String currentServer;
        boolean otherUser;
        /** Notebooks the notes question is about; -1 when unknown. */
        int askedNotebooks = -1;
        /** Why the notes did not move, on the pages that ask about them. */
        String notesProblem;
        int hiddenNotebooks, movedNotebooks, uploadedNotebooks, unsyncedNotebooks;
        boolean notesMoved, notesUploaded, notesToReturn;
        /** Books the server lacks whose file is on this tablet. */
        int missingBooks;
        /** BOOX stops this app some minutes after the user leaves it, see {@link FreezeCheck#stopped}. */
        boolean stoppedInBackground;
        /** The server has a newer version of this app; whether Android lets this app install it, and its download runs. */
        boolean updateAvailable, mayInstall, updating;
        String updateProblem;
        /** A book upload is under way: {uploadDone} of {uploadTotal} so far. */
        boolean uploadingBooks;
        int uploadDone, uploadTotal;
        /** Books that could not be uploaded, and why a whole upload failed, if it did. */
        int skippedBooks;
        String booksProblem;
    }

    interface Actions {
        void connect(String server, String code, boolean acceptedHttp);
        void continuePair();
        void replacePairing();
        void askNotes();
        void moveNotes();
        void hideNotes();
        void cancel();
        void check();
        void uploadBooks();
        void stopBooks();
        void confirmUnpair();
        void unpair();
        void stop();
        void storage();
        void update();
    }

    private final Typeface heading, body, mono;
    private final Data data;
    private final Actions actions;
    private LinearLayout content;
    private EditText server, code;
    private TextView footer;

    CompanionScreen(Context context, Data data, Actions actions) {
        super(context);
        this.data = data;
        this.actions = actions;
        heading = Typeface.create(getResources().getFont(R.font.archivo), 800, false);
        body = getResources().getFont(R.font.inter);
        mono = getResources().getFont(R.font.geist_mono);
        setOrientation(VERTICAL);
        setBackgroundColor(Color.WHITE);
        setLayoutTransition(null);
        setFocusableInTouchMode(true);
        header();
        ScrollView scroll = new ScrollView(context);
        scroll.setFillViewport(true);
        scroll.setOverScrollMode(OVER_SCROLL_NEVER);
        content = column();
        int padding = getResources().getConfiguration().screenWidthDp < 600 ? 24 : 64;
        content.setPadding(dp(padding), dp(64), dp(padding), dp(64));
        scroll.addView(content, new ScrollView.LayoutParams(-1, -2));
        addView(scroll, new LayoutParams(-1, 0, 1));
        footer = label(footerText(), 14);
        footer.setPadding(dp(padding), dp(24), dp(padding), dp(24));
        LinearLayout foot = column();
        line(foot, 2);
        foot.addView(footer);
        addView(foot);
        build();
    }

    String serverText() { return server == null ? data.server : server.getText().toString(); }
    String codeText() { return code == null ? data.code : code.getText().toString(); }

    private void header() {
        LinearLayout row = row();
        row.setPadding(dp(32), 0, dp(32), 0);
        row.setMinimumHeight(dp(71));
        LayoutParams logo = new LayoutParams(dp(32), dp(32));
        logo.rightMargin = dp(12);
        row.addView(image(R.drawable.ic_floox, 32), logo);
        TextView title = text("Floox Companion", 28, heading);
        title.setLetterSpacing(-0.03f);
        row.addView(title, new LayoutParams(0, -2, 1));
        TextView tag = label(switch (data.page) {
            case PROGRESS -> data.unpairing ? "Unpairing" : "Pairing";
            case PAIRED, UNPAIR, REPLACE -> "Paired";
            case FROZEN, UNREACHABLE, CODE, ERROR -> "Needs attention";
            case ONYX, NOTES -> "Before you connect";
            case MOVE -> data.paired ? "Paired" : "Before you connect";
            default -> "Not paired";
        }, 11);
        tag.setPadding(dp(6), dp(4), dp(6), dp(4));
        tag.setBackground(outline(1, false));
        row.addView(tag);
        addView(row);
        line(this, 1);
    }

    private void build() {
        if (data.page == Page.UNPAIR) { dialog(); return; }
        switch (data.page) {
            case PAIR, HTTP -> hero("Pair this tablet.", "Sync your books and notes with your Floox server.", R.drawable.art_pair);
            case PROGRESS -> hero(data.unpairing ? "Unpairing your tablet." : data.paired && data.moving ? "Moving your notes." : "Pairing your tablet.", "Keep Floox Companion open.", R.drawable.art_progress);
            case PAIRED -> hero("You’re paired.", "Books and notes sync with your Floox server.", R.drawable.art_paired);
            case FROZEN -> hero("BOOX will freeze this app.", "To stop that, take Floox Companion off the freeze list.", R.drawable.art_frozen);
            case UNREACHABLE -> hero("Can’t reach your server.", data.server, R.drawable.art_server);
            case CODE -> hero("Use a new code.", "This code has expired, was used, or is not valid.", R.drawable.art_code);
            case ONYX -> hero("Switch from Onyx?", "This tablet is signed in to an Onyx account.", R.drawable.art_onyx);
            case REPLACE -> hero("Replace the current pairing?", "This tablet is already paired.", R.drawable.art_onyx);
            case MOVE -> hero("Move your notes to Floox?", (data.askedNotebooks > 0 ? notebooks(data.askedNotebooks) + " on this tablet " + (data.askedNotebooks == 1 ? "belongs" : "belong")
                    : "Notes on this tablet belong") + " to another account. Move them to use them with Floox.", R.drawable.art_onyx);
            case NOTES -> hero("Your notes will be hidden.", "Notes on this tablet belong to another account.", R.drawable.art_onyx);
            case ERROR -> hero("Let’s fix this.", "Check the message below, then try again.", R.drawable.art_server);
            default -> { }
        }
        if (data.page == Page.PAIR || data.page == Page.HTTP || data.page == Page.CODE) {
            form();
            return;
        }
        if (data.page == Page.PROGRESS) {
            progress();
            if (!data.unpairing) {
                gap(content, 48);
                Button stop = button(data.stopping ? "Stopping…" : "Stop and unpair", false, 0, actions::stop);
                stop.setEnabled(!data.stopping);
                content.addView(stop);
            }
            return;
        }
        if (data.page == Page.ONYX) {
            gap(content, 48);
            content.addView(notice("You will be signed out", "Pairing signs this tablet out of Onyx and stops BOOX cloud sync. Files and notes on this tablet stay here."));
            gap(content, 48);
            content.addView(text("Download any cloud-only books you want to keep before you continue.", 22, body));
            gap(content, 48);
            actions("Continue", R.drawable.ic_right, actions::continuePair, "Cancel", actions::cancel);
            return;
        }
        if (data.page == Page.REPLACE) {
            gap(content, 48);
            line(content, 2);
            detail(data.currentServer, data.otherUser ? "Server" : "Current server", R.drawable.ic_link);
            if (!data.otherUser) detail(data.server, "New server", R.drawable.ic_link);
            gap(content, 48);
            content.addView(notice("Syncing will change", (data.otherUser
                    ? "The new code is for another Floox account on this server. The tablet stops syncing with the current account"
                    : "The tablet stops syncing with the current server and starts syncing with the new one")
                    + ". Nothing is deleted."));
            gap(content, 48);
            content.addView(text("To go back, you need a new pairing code from the current " + (data.otherUser ? "account." : "server."), 22, body));
            gap(content, 48);
            actions("Replace pairing", R.drawable.ic_right, actions::replacePairing, "Cancel", actions::cancel);
            return;
        }
        if (data.page == Page.MOVE) {
            gap(content, 48);
            if (data.notesProblem != null) {
                content.addView(notice("Not moved", data.notesProblem));
                gap(content, 32);
            }
            content.addView(notice("They leave the other account", "Nothing is deleted. After the move, this tablet no longer shows these notes when you sign in to the other account. Unpairing gives them back to it."));
            gap(content, 48);
            content.addView(text("Close any open note first." + (data.paired ? "" : " If you keep them hidden, they stay on this tablet but don’t sync with Floox."), 22, body));
            gap(content, 48);
            actions("Move notes", R.drawable.ic_right, actions::moveNotes, "Cancel", actions::cancel);
            if (!data.paired) {
                gap(content, 24);
                content.addView(button("Keep them hidden", false, 0, actions::hideNotes));
            }
            return;
        }
        if (data.page == Page.NOTES) {
            gap(content, 48);
            if (data.notesProblem != null) {
                content.addView(notice("Not moved", data.notesProblem));
                gap(content, 32);
            }
            content.addView(notice("They are not deleted", "BOOX shows only the notes of the account in use. After pairing, your current notes stay on this tablet but you won’t see them, and they won’t sync with Floox."));
            gap(content, 48);
            content.addView(text("To see them again, unpair and sign in to the account they came from.", 22, body));
            gap(content, 48);
            actions("Pair anyway", R.drawable.ic_right, actions::hideNotes, "Cancel", actions::cancel);
            return;
        }
        gap(content, 48);
        if (data.page == Page.PAIRED) {
            line(content, 2);
            uploads();
            if (data.uploadingBooks)
                detail("Uploading books: " + data.uploadDone + " of " + data.uploadTotal, "Keep Floox Companion open", 0);
            else if (data.skippedBooks > 0)
                detail(data.skippedBooks + (data.skippedBooks == 1 ? " book could" : " books could") + " not be uploaded", "Their files changed on this tablet", 0);
            detail(data.server, "Server address", R.drawable.ic_link);
            if (data.accountName != null || data.accountEmail != null)
                detail(data.accountName == null ? data.accountEmail : data.accountName, data.accountName == null ? "Account" : data.accountEmail, R.drawable.ic_user);
            detail(data.tablet, "Tablet name", R.drawable.ic_tablet);
            detail(data.checked, "Last check · Connected", 0);
            if (!data.uploadingBooks && data.updateAvailable) {
                gap(content, 32);
                content.addView(notice("Update Floox Companion", data.updateProblem != null ? data.updateProblem
                        : "Your server has a newer version of this app. Your pairing and settings stay. The app closes when the update is done."
                        + (data.mayInstall ? "" : " Android first asks you to allow installs from Floox Companion.")));
                gap(content, 24);
                Button update = button(data.updating ? "Downloading…" : "Update", false, 0, actions::update);
                update.setEnabled(!data.updating);
                content.addView(update);
            }
            if (!data.uploadingBooks && data.booksProblem != null) {
                gap(content, 32);
                content.addView(notice("Needs attention", data.booksProblem));
                gap(content, 24);
                content.addView(button("Upload books", false, 0, actions::uploadBooks));
            } else if (!data.uploadingBooks && data.missingBooks > 0) {
                gap(content, 32);
                content.addView(notice("Some books are only on this tablet", (data.missingBooks == 1
                        ? "The file of 1 book is not on your Floox server, so you can’t download it or read it on another tablet. Don’t delete it here until it is uploaded."
                        : "The files of " + data.missingBooks + " books are not on your Floox server, so you can’t download them or read them on another tablet. Don’t delete them here until they are uploaded.")));
                gap(content, 24);
                content.addView(button("Upload books", false, 0, actions::uploadBooks));
            }
            if (!data.uploadingBooks && data.stoppedInBackground) {
                gap(content, 32);
                content.addView(notice("Let this app run in the background", getResources().getString(R.string.background_steps)));
            }
            if (data.hiddenNotebooks > 0) {
                gap(content, 32);
                content.addView(notice("Some notes are hidden", notebooks(data.hiddenNotebooks) + " on this tablet " + (data.hiddenNotebooks == 1 ? "is" : "are")
                        + " not in your Floox account, so you can’t see " + (data.hiddenNotebooks == 1 ? "it" : "them") + "."));
                gap(content, 24);
                content.addView(button("Move notes", false, 0, actions::askNotes));
            }
        } else if (data.page == Page.FROZEN) {
            content.addView(notice("Change this app only", getResources().getString(R.string.freeze_steps)));
        } else if (data.page == Page.UNREACHABLE) {
            content.addView(notice("Check your connection", "Check Wi-Fi and make sure your Floox server is running. Then check again."));
            gap(content, 48);
            detail(data.checked, "Last successful check", 0);
        } else {
            content.addView(notice("Needs attention", data.error == null ? "Check again." : data.error));
        }
        if (!data.storageAccess) {
            gap(content, 32);
            content.addView(notice("Allow file access", "Allow Floox Companion to access files before connecting."));
            gap(content, 24);
            content.addView(button("Open settings", false, 0, actions::storage));
        }
        gap(content, 48);
        if (data.uploadingBooks) { // one operation at a time: no other action while it runs
            Button stop = button(data.stopping ? "Stopping…" : "Stop", false, 0, actions::stopBooks);
            stop.setEnabled(!data.stopping);
            content.addView(stop);
            return;
        }
        actions(data.interrupted ? "Continue" : "Check again", R.drawable.ic_check, actions::check,
                data.canUnpair ? "Unpair" : data.page == Page.UNREACHABLE ? "Back" : null,
                data.canUnpair ? actions::confirmUnpair : actions::cancel);
    }

    private static String notebooks(int n) { return n + (n == 1 ? " notebook" : " notebooks"); }

    private void uploads() {
        if (data.notesUploaded && data.movedNotebooks > 0)
            detail("All notes are on your server", notebooks(data.movedNotebooks) + " moved", 0);
        else if (data.movedNotebooks > 0)
            detail("Uploading notes: " + data.uploadedNotebooks + " of " + data.movedNotebooks, "If this stops, open Notes and tap Sync", 0);
        if (data.unsyncedNotebooks > 0)
            detail(notebooks(data.unsyncedNotebooks) + " not uploaded", "Sync is off for " + (data.unsyncedNotebooks == 1 ? "it" : "them") + " in Notes", 0);
    }

    private void form() {
        gap(content, 48);
        if (data.notesToReturn) {
            content.addView(notice("Your notes are not back yet", "The notes you moved to Floox are still on this tablet, but not back in their old account. Open the Notes app once, then try again."));
            gap(content, 24);
            content.addView(button("Give notes back", false, 0, actions::unpair));
            gap(content, 48);
        }
        if (data.page == Page.CODE) {
            content.addView(notice("Get a new pairing code", "In Floox, open Settings / Devices and choose Pair a tablet."));
            gap(content, 48);
        } else {
            line(content, 2);
            gap(content, 32);
        }
        server = input("Server address", "https://floox.example.org", data.server, false);
        gap(content, 32);
        code = input(data.page == Page.CODE ? "New pairing code" : "Pairing code", "8-character code", data.code, true);
        gap(content, 48);
        LinearLayout http = notice("Unencrypted connection", getResources().getString(R.string.warning_cleartext));
        LinearLayout httpGroup = column();
        httpGroup.addView(http);
        gap(httpGroup, 48);
        content.addView(httpGroup);
        Button connect = button("Connect", true, R.drawable.ic_right, () -> actions.connect(serverText(), codeText(), serverText().trim().startsWith("http://")));
        Runnable updateHttp = () -> {
            boolean insecure = serverText().trim().startsWith("http://");
            httpGroup.setVisibility(insecure ? VISIBLE : GONE);
            connect.setText(insecure ? "CONNECT ANYWAY" : "CONNECT");
            footer.setText(insecure ? "GET A CODE IN FLOOX · SETTINGS / DEVICES" : footerText());
        };
        server.addTextChangedListener(new TextWatcher() {
            public void beforeTextChanged(CharSequence s, int start, int count, int after) { }
            public void onTextChanged(CharSequence s, int start, int before, int count) { updateHttp.run(); }
            public void afterTextChanged(Editable s) { }
        });
        updateHttp.run();
        if (data.error != null) {
            content.addView(notice("Check these details", data.error));
            gap(content, 24);
        }
        if (!data.storageAccess) {
            content.addView(notice("Allow file access", "Allow Floox Companion to access files before connecting."));
            gap(content, 24);
            content.addView(button("Open settings", false, 0, actions::storage));
            gap(content, 24);
        }
        connect.setEnabled(data.storageAccess);
        content.addView(connect);
        if (data.page == Page.PAIR && !serverText().startsWith("http://")) {
            gap(content, 48);
            content.addView(text("Get a pairing code in Floox, under Settings / Devices.", 18, body));
        }
    }

    private void hero(String title, String subtitle, int art) {
        LinearLayout row = row();
        LinearLayout words = column();
        TextView h = text(title, 64, heading);
        h.setLetterSpacing(-0.03f);
        h.setLineSpacing(0, 1.05f);
        h.setAccessibilityHeading(true);
        words.addView(h);
        gap(words, 24);
        words.addView(text(subtitle, 22, body));
        row.addView(words, new LayoutParams(0, -2, 1));
        ImageView image = image(art, 180);
        LayoutParams p = new LayoutParams(dp(180), dp(180));
        p.leftMargin = dp(32);
        row.addView(image, p);
        content.addView(row);
    }

    private EditText input(String name, String hint, String value, boolean pairingCode) {
        LinearLayout group = column();
        TextView label = label(name, 12);
        group.addView(label);
        gap(group, 8);
        EditText field = new EditText(getContext());
        field.setId(View.generateViewId());
        label.setLabelFor(field.getId());
        field.setSingleLine(true);
        field.setTextSize(TypedValue.COMPLEX_UNIT_SP, 18);
        field.setTypeface(body);
        field.setTextColor(Color.BLACK);
        field.setHintTextColor(Color.BLACK);
        field.setInputType(InputType.TYPE_CLASS_TEXT | (pairingCode ? InputType.TYPE_TEXT_FLAG_CAP_CHARACTERS | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS : InputType.TYPE_TEXT_VARIATION_URI));
        if (pairingCode) field.setFilters(new InputFilter[]{new InputFilter.AllCaps(), new InputFilter.LengthFilter(8)});
        field.setPadding(dp(24), 0, dp(24), 0);
        field.setBackground(outline(1, false));
        field.setHint(hint);
        field.setText(value);
        field.setSelectAllOnFocus(true);
        group.addView(field, new LayoutParams(-1, dp(64)));
        content.addView(group);
        return field;
    }

    private void progress() {
        gap(content, 48);
        line(content, 2);
        String[] steps = data.unpairing ? new String[]{"Stopping sync", "Signing out", "Switching back", "Restoring sync"}
                : data.moving ? new String[]{"Connecting to server", "Switching sync", "Signing in", "Starting library sync", "Moving your notes"}
                : new String[]{"Connecting to server", "Switching sync", "Signing in", "Starting library sync"};
        for (int i = 0; i < steps.length; i++) {
            LinearLayout row = row();
            row.setPadding(0, dp(24), 0, dp(24));
            LinearLayout mark = row();
            mark.setGravity(Gravity.CENTER);
            mark.setBackground(outline(2, i < data.progress));
            if (i < data.progress) {
                ImageView check = image(R.drawable.ic_check, 32);
                check.setColorFilter(Color.WHITE);
                mark.addView(check);
            } else if (i == data.progress) {
                View dot = new View(getContext());
                dot.setBackgroundColor(Color.BLACK);
                mark.addView(dot, new LayoutParams(dp(16), dp(16)));
            }
            row.addView(mark, new LayoutParams(dp(48), dp(48)));
            TextView word = text(steps[i], 22, i == data.progress ? Typeface.create(body, 600, false) : body);
            LayoutParams p = new LayoutParams(0, -2, 1);
            p.leftMargin = dp(24);
            row.addView(word, p);
            if (i == data.progress) {
                row.addView(label("Now", 14));
                // Below the edge of small screens otherwise.
                row.post(() -> row.requestRectangleOnScreen(new Rect(0, 0, row.getWidth(), row.getHeight()), true));
            }
            content.addView(row);
            line(content, 2);
        }
    }

    private void detail(String value, String caption, int icon) {
        LinearLayout row = row();
        row.setPadding(0, dp(16), 0, dp(16));
        if (icon != 0) {
            LayoutParams p = new LayoutParams(dp(24), dp(24));
            p.rightMargin = dp(16);
            row.addView(image(icon, 24), p);
        }
        LinearLayout words = column();
        words.addView(text(value == null ? "" : value, 16, Typeface.create(body, 600, false)));
        if (caption != null && !caption.isEmpty()) {
            gap(words, 4);
            words.addView(text(caption, 12, mono));
        }
        row.addView(words, new LayoutParams(0, -2, 1));
        content.addView(row);
        line(content, 1);
    }

    private LinearLayout notice(String title, String message) {
        LinearLayout box = row();
        box.setGravity(Gravity.TOP);
        box.setPadding(dp(24), dp(24), dp(24), dp(24));
        box.setBackground(outline(2, false));
        LayoutParams p = new LayoutParams(dp(32), dp(32));
        p.rightMargin = dp(16);
        box.addView(image(R.drawable.ic_warning, 32), p);
        LinearLayout words = column();
        TextView heading = label(title, 16);
        heading.setTypeface(Typeface.create(mono, 600, false));
        words.addView(heading);
        gap(words, 8);
        TextView text = text(message, 18, body);
        text.setLineSpacing(data.page == Page.FROZEN ? dp(16) : 0, 1.5f);
        words.addView(text);
        box.addView(words, new LayoutParams(0, -2, 1));
        return box;
    }

    private void dialog() {
        content.setGravity(Gravity.CENTER_VERTICAL);
        LinearLayout dialog = column();
        dialog.setBackground(outline(3, false));
        dialog.setPadding(dp(48), dp(48), dp(48), dp(48));
        dialog.addView(label("Confirm", 12));
        gap(dialog, 24);
        TextView title = text("Unpair this tablet?", 40, heading);
        title.setLetterSpacing(-0.03f);
        title.setAccessibilityHeading(true);
        dialog.addView(title);
        gap(dialog, 24);
        dialog.addView(text(data.server, 16, mono));
        gap(dialog, 24);
        dialog.addView(text("This tablet will stop syncing with Floox. Books stay here. Your notes stay too, but BOOX hides them until you pair again or sign in to the account they came from.", 22, body));
        if (data.notesMoved) {
            gap(dialog, 24);
            dialog.addView(text("The notes you moved go back to their old account.", 22, body));
        }
        gap(dialog, 24);
        dialog.addView(text("To use BOOX cloud again, sign in to your Onyx account in Settings.", 22, body));
        gap(dialog, 36);
        line(dialog, 2);
        gap(dialog, 32);
        LinearLayout buttons = row();
        buttons.addView(button("Cancel", false, 0, actions::cancel));
        buttons.addView(new View(getContext()), new LayoutParams(0, 1, 1));
        Button unpair = button("Unpair", true, 0, actions::unpair);
        ignoreDoubleTap(unpair);
        buttons.addView(unpair);
        dialog.addView(buttons);
        content.addView(dialog);
    }

    private void actions(String primary, int icon, Runnable first, String secondary, Runnable second) {
        LinearLayout row = row();
        Button action = button(primary, true, icon, first);
        action.setEnabled(!data.interrupted || data.storageAccess);
        if (data.page == Page.ONYX || data.page == Page.REPLACE || data.page == Page.MOVE || data.page == Page.NOTES) ignoreDoubleTap(action);
        row.addView(action);
        row.addView(new View(getContext()), new LayoutParams(0, 1, 1));
        if (secondary != null) row.addView(button(secondary, false, 0, second));
        content.addView(row);
    }

    /** The second tap on the button that opened a question must not answer it. */
    private static void ignoreDoubleTap(Button button) {
        if (!button.isEnabled()) return;
        button.setEnabled(false);
        button.postDelayed(() -> button.setEnabled(true), 500);
    }

    private Button button(String title, boolean primary, int icon, Runnable click) {
        Button button = new Button(getContext());
        button.setText(title.toUpperCase(Locale.ROOT));
        button.setTypeface(mono);
        button.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        button.setLetterSpacing(0.08f);
        button.setTextColor(primary ? Color.WHITE : Color.BLACK);
        button.setBackground(outline(1, primary));
        button.setStateListAnimator(null);
        button.setMinHeight(0);
        button.setMinimumHeight(0);
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        button.setPadding(dp(32), 0, dp(32), 0);
        button.setLayoutParams(new LayoutParams(-2, dp(64)));
        if (icon != 0) {
            android.graphics.drawable.Drawable drawable = getResources().getDrawable(icon, null).mutate();
            drawable.setTint(primary ? Color.WHITE : Color.BLACK);
            drawable.setBounds(0, 0, dp(22), dp(22));
            button.setCompoundDrawablePadding(dp(12));
            button.setCompoundDrawables(icon == R.drawable.ic_right ? null : drawable, null, icon == R.drawable.ic_right ? drawable : null, null);
        }
        button.setOnClickListener(v -> click.run());
        return button;
    }

    private String footerText() {
        return switch (data.page) {
            case PAIR -> "BOOKS & NOTES · YOUR SERVER";
            case HTTP -> "GET A CODE IN FLOOX · SETTINGS / DEVICES";
            case CODE -> "GET A NEW CODE IN FLOOX · SETTINGS / DEVICES";
            case UNREACHABLE -> data.canUnpair ? "YOUR PAIRING IS STILL SAVED" : "CHECK SERVER ADDRESS AND WI-FI";
            case ONYX, PROGRESS -> data.server.toUpperCase(Locale.ROOT);
            default -> data.tablet.toUpperCase(Locale.ROOT);
        };
    }

    private TextView label(String value, int size) {
        TextView t = text(value.toUpperCase(Locale.ROOT), size, mono);
        t.setLetterSpacing(0.08f);
        return t;
    }

    private TextView text(String value, int size, Typeface font) {
        TextView t = new TextView(getContext());
        t.setText(value);
        t.setTextColor(Color.BLACK);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, size);
        t.setTypeface(font);
        t.setIncludeFontPadding(false);
        t.setLineSpacing(0, 1.5f);
        return t;
    }

    private ImageView image(int resource, int size) {
        ImageView image = new ImageView(getContext());
        image.setImageResource(resource);
        image.setLayoutParams(new LayoutParams(dp(size), dp(size)));
        image.setImportantForAccessibility(IMPORTANT_FOR_ACCESSIBILITY_NO);
        return image;
    }

    private GradientDrawable outline(int width, boolean fill) {
        GradientDrawable d = new GradientDrawable();
        d.setColor(fill ? Color.BLACK : Color.WHITE);
        d.setStroke(dp(width), Color.BLACK);
        return d;
    }

    private LinearLayout column() {
        LinearLayout l = new LinearLayout(getContext());
        l.setOrientation(VERTICAL);
        l.setLayoutParams(new LayoutParams(-1, -2));
        return l;
    }

    private LinearLayout row() {
        LinearLayout l = new LinearLayout(getContext());
        l.setOrientation(HORIZONTAL);
        l.setGravity(Gravity.CENTER_VERTICAL);
        l.setLayoutParams(new LayoutParams(-1, -2));
        return l;
    }

    private void line(LinearLayout parent, int height) {
        View line = new View(getContext());
        line.setBackgroundColor(Color.BLACK);
        parent.addView(line, new LayoutParams(-1, dp(height)));
    }

    private void gap(LinearLayout parent, int size) { parent.addView(new View(getContext()), new LayoutParams(1, dp(size))); }
    private int dp(int value) { return Math.round(value * getResources().getDisplayMetrics().density); }
}
