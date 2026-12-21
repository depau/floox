package eu.depau.floox.companion;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.text.InputType;
import android.util.Log;
import android.util.TypedValue;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Functional placeholder screen: status, warnings, pairing fields and actions.
 * The e-ink UI from the design mockups replaces it later.
 */
public final class MainActivity extends Activity {
    private static final String TAG = "FlooxCompanion";
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final Handler main = new Handler(Looper.getMainLooper());
    private PairingMachine machine;
    private TextView status, warnings, message;
    private EditText server, code;
    private Button pair, resume, unpair, storage;
    private PairingMachine.Status last;
    private boolean busy;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        machine = new PairingMachine(new AndroidNativeBridge(this), new StateStore.FileStore(getFilesDir()), new FlooxApi.Http());
        machine.setListener(new PairingMachine.Listener() {
            @Override public void step(String operation, String step) { main.post(() -> message.setText(getString(R.string.progress_connecting) + " " + step)); }
            @Override public void warning(String text, Exception cause) { Log.w(TAG, text, cause); }
        });
        setContentView(layout());
        prefill(getIntent());
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        prefill(intent);
    }

    @Override
    protected void onResume() {
        super.onResume();
        refresh();
    }

    @Override
    protected void onDestroy() {
        worker.shutdown();
        super.onDestroy();
    }

    /** Fills the fields from a flooxcompanion://pair link or from server/code extras. */
    private void prefill(Intent intent) {
        if (intent == null) return;
        Uri data = intent.getData();
        String s = intent.getStringExtra(PairingRequest.EXTRA_SERVER), c = intent.getStringExtra(PairingRequest.EXTRA_CODE);
        if (data == null && s == null && c == null) return;
        try {
            PairingRequest req = data != null ? PairingRequest.fromUri(data.toString()) : PairingRequest.of(s, c);
            server.setText(req.server);
            code.setText(req.code);
            message.setText("");
        } catch (Exception e) {
            message.setText(getString(R.string.error_title) + ": " + e.getMessage());
        }
    }

    private View layout() {
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, 24, getResources().getDisplayMetrics());
        root.setPadding(pad, pad, pad, pad);
        TextView title = text(getString(R.string.app_name), 28);
        status = text(getString(R.string.status_loading), 18);
        warnings = text("", 16);
        server = new EditText(this);
        server.setHint("https://floox.example");
        server.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        code = new EditText(this);
        code.setHint("ABCD2345");
        code.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_CAP_CHARACTERS);
        pair = button(getString(R.string.action_pair), v -> confirmPair());
        resume = button(getString(R.string.action_continue), v -> run(() -> machine.resume()));
        unpair = button(getString(R.string.action_unpair), v -> run(() -> machine.unpair()));
        storage = button(getString(R.string.action_open_settings), v -> startActivity(
                new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:" + getPackageName()))));
        message = text("", 16);
        for (View v : new View[]{title, status, warnings, text(getString(R.string.hint_pair_code), 14), server, code, pair, resume, unpair, storage, message})
            root.addView(v);
        ScrollView scroll = new ScrollView(this);
        scroll.addView(root);
        return scroll;
    }

    private TextView text(String s, int sp) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, sp);
        t.setPadding(0, 8, 0, 8);
        return t;
    }

    private Button button(String label, View.OnClickListener l) {
        Button b = new Button(this);
        b.setText(label);
        b.setOnClickListener(l);
        return b;
    }

    private void confirmPair() {
        PairingRequest req;
        try { req = PairingRequest.of(server.getText().toString(), code.getText().toString()); }
        catch (Exception e) { message.setText(getString(R.string.error_title) + ": " + e.getMessage()); return; }
        StringBuilder note = new StringBuilder();
        if (req.insecure) note.append(getString(R.string.warning_cleartext)).append("\n\n");
        if (last != null && last.onyxSignedIn)
            note.append("This tablet leaves the BOOX cloud. Notes and files stay on the tablet.");
        if (note.length() == 0) { run(() -> machine.pair(req.server, req.code)); return; }
        new AlertDialog.Builder(this).setMessage(note.toString().trim())
                .setPositiveButton(R.string.action_pair, (d, w) -> run(() -> machine.pair(req.server, req.code)))
                .setNegativeButton(android.R.string.cancel, null).show();
    }

    interface Job { void run() throws Exception; }

    private void run(Job job) {
        if (busy) return;
        busy = true;
        render();
        worker.execute(() -> {
            String error = null;
            try { job.run(); }
            catch (Exception e) { Log.w(TAG, "operation failed", e); error = describe(e); }
            String result = error;
            main.post(() -> {
                busy = false;
                message.setText(result == null ? "" : getString(R.string.error_title) + ": " + result);
                refresh();
            });
        });
    }

    static String describe(Exception e) {
        if (e instanceof FlooxApi.HttpStatus h) {
            if (h.status == 401) return "This pairing code is wrong, expired or already used. Get a new code in Floox.";
            if (h.status == 409) return "This Floox account is linked to a different BOOX account.";
        }
        return e.getMessage();
    }

    private void refresh() {
        worker.execute(() -> {
            Boolean frozen = FreezeCheck.frozen(getPackageName());
            PairingMachine.Status st = null;
            String error = null;
            try { st = machine.status(); }
            catch (Exception e) { Log.w(TAG, "status failed", e); error = e.getMessage(); }
            PairingMachine.Status result = st;
            String failure = error;
            main.post(() -> {
                last = result;
                StringBuilder w = new StringBuilder();
                if (Boolean.TRUE.equals(frozen)) w.append(getString(R.string.warning_frozen)).append('\n');
                if (!Environment.isExternalStorageManager()) w.append(getString(R.string.warning_storage)).append('\n');
                if (result != null && result.insecure) w.append(getString(R.string.warning_cleartext)).append('\n');
                warnings.setText(w.toString().trim());
                if (result == null) status.setText(failure);
                else if (result.removed) status.setText(R.string.status_removed);
                else if (result.paired) status.setText(getString(R.string.status_paired, result.server));
                else if (result.operation != null) status.setText("The last " + result.operation + " did not finish.");
                else status.setText(getString(R.string.status_unpaired)
                        + (result.onyxSignedIn ? "" : "\n" + getString(R.string.hint_onyx_signin)));
                render();
            });
        });
    }

    private void render() {
        boolean access = Environment.isExternalStorageManager();
        storage.setVisibility(access ? View.GONE : View.VISIBLE);
        pair.setEnabled(!busy && access);
        resume.setVisibility(last != null && last.operation != null ? View.VISIBLE : View.GONE);
        resume.setEnabled(!busy && access);
        unpair.setVisibility(last != null && last.canUnpair ? View.VISIBLE : View.GONE);
        unpair.setEnabled(!busy && access);
    }
}
