package app.potts;

import android.app.Activity;
import android.content.*;
import android.graphics.Insets;
import android.net.Uri;
import android.os.*;
import android.view.*;
import android.webkit.*;
import android.widget.*;

public class MainActivity extends Activity {
    private WebView web;
    private TextView msg;
    private FrameLayout root;
    private String shown;
    private boolean visible;
    ValueCallback<Uri[]> picking;
    private final Handler h = new Handler(Looper.getMainLooper());

    @Override protected void onCreate(Bundle b) {
        super.onCreate(b);
        root = new FrameLayout(this);
        web = new WebView(this);
        web.setVisibility(View.INVISIBLE);
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setMediaPlaybackRequiresUserGesture(false); // answers are read sentence by sentence
        s.setAllowFileAccess(false);
        s.setAllowContentAccess(false);
        web.setWebViewClient(new Links(this));
        web.setWebChromeClient(new Files(this));
        msg = new TextView(this);
        msg.setGravity(Gravity.CENTER);
        msg.setTextSize(18);
        msg.setPadding(48, 48, 48, 48);
        msg.setText("Starting Potts");
        msg.setOnClickListener(v -> { if (NodeService.url == null) { msg.setText("Starting Potts"); launch(); } });
        root.addView(web);
        root.addView(msg);
        root.setOnApplyWindowInsetsListener((v, in) -> { // Android 15 draws apps under the system bars
            if (Build.VERSION.SDK_INT >= 30) {
                Insets i = in.getInsets(WindowInsets.Type.systemBars() | WindowInsets.Type.ime() | WindowInsets.Type.displayCutout());
                v.setPadding(i.left, i.top, i.right, i.bottom);
                return WindowInsets.CONSUMED;
            }
            v.setPadding(in.getSystemWindowInsetLeft(), in.getSystemWindowInsetTop(), in.getSystemWindowInsetRight(), in.getSystemWindowInsetBottom());
            return in.consumeSystemWindowInsets();
        });
        setContentView(root);
        if (Build.VERSION.SDK_INT >= 33) requestPermissions(new String[]{"android.permission.POST_NOTIFICATIONS"}, 1);
        launch();
    }

    private void launch() {
        NodeService.error = null;
        startForegroundService(new Intent(this, NodeService.class));
    }

    private final Runnable watch = this::tick;

    private void tick() {
        if (!visible) return;
        String u = NodeService.url;
        if (u != null && !u.equals(shown)) {
            shown = u;
            web.loadUrl(u);
            web.setVisibility(View.VISIBLE);
            msg.setVisibility(View.GONE);
        } else if (u == null && (shown != null || NodeService.error != null)) {
            shown = null;
            web.setVisibility(View.INVISIBLE);
            msg.setVisibility(View.VISIBLE);
            msg.setText((NodeService.error != null ? NodeService.error : "Potts is stopped.") + "\n\nTap to start again");
        }
        h.postDelayed(watch, 300);
    }

    /** Keeps the page inside Potts; other https links open in the browser. */
    private static class Links extends WebViewClient {
        private final MainActivity a;
        Links(MainActivity a) { this.a = a; }
        @Override public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest r) {
            if ("127.0.0.1".equals(r.getUrl().getHost())) return false;
            if ("potts".equals(r.getUrl().getScheme()) && r.isForMainFrame()) {
                String what = r.getUrl().getHost();
                if ("save".equals(what)) a.askWhereToSave(r.getUrl().getQueryParameter("name"));
                if ("say".equals(what)) a.say(r.getUrl().getQueryParameter("lang"));
                if ("hush".equals(what) && a.voice != null) a.voice.stop();
                return true;
            }
            if ("https".equals(r.getUrl().getScheme())) try { a.startActivity(new Intent(Intent.ACTION_VIEW, r.getUrl())); } catch (ActivityNotFoundException ignored) { }
            return true;
        }
    }

    private static class Files extends WebChromeClient {
        private final MainActivity a;
        Files(MainActivity a) { this.a = a; }
        @Override public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> cb, FileChooserParams p) {
            if (a.picking != null) a.picking.onReceiveValue(null);
            a.picking = cb;
            try { a.startActivityForResult(new Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*"), 7); }
            catch (ActivityNotFoundException e) { a.picking = null; return false; }
            return true;
        }
        @Override public boolean onJsConfirm(WebView v, String url, String text, JsResult r) {
            new android.app.AlertDialog.Builder(a).setMessage(text).setPositiveButton("Yes", (d, w) -> r.confirm())
                .setNegativeButton("Cancel", (d, w) -> r.cancel()).setOnCancelListener(d -> r.cancel()).show();
            return true;
        }
    }

    @Override protected void onResume() { super.onResume(); visible = true; web.onResume(); h.removeCallbacks(watch); h.post(watch); }
    @Override protected void onPause() { super.onPause(); visible = false; }
    @Override public void onBackPressed() { moveTaskToBack(true); }

    /** The page hands generated code to the core; the person then picks where it goes. */
    void askWhereToSave(String name) {
        name = name == null ? "potts.txt" : name.replaceAll("[^A-Za-z0-9._-]", "_");
        try { startActivityForResult(new Intent(Intent.ACTION_CREATE_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("application/octet-stream").putExtra(Intent.EXTRA_TITLE, name), 8); }
        catch (ActivityNotFoundException e) { Toast.makeText(this, "No app can save files here.", Toast.LENGTH_LONG).show(); }
    }

    android.speech.tts.TextToSpeech voice;

    /** Reads the held text with the phone's own voice, which works offline for its installed languages. */
    void say(String lang) {
        final java.util.Locale l = new java.util.Locale(lang == null || !lang.matches("[a-z]{2,3}") ? "en" : lang);
        if (voice != null) { new Thread(() -> speak(l)).start(); return; }
        voice = new android.speech.tts.TextToSpeech(getApplicationContext(), st -> {
            if (st == android.speech.tts.TextToSpeech.SUCCESS) new Thread(() -> speak(l)).start();
            else { voice = null; quiet("This phone has no voice installed."); }
        });
    }

    private void speak(java.util.Locale l) {
        android.speech.tts.TextToSpeech v = voice;
        if (v == null) return;
        try {
            java.io.ByteArrayOutputStream o = new java.io.ByteArrayOutputStream();
            try (java.io.InputStream in = NodeService.open("/api/held").getInputStream()) {
                byte[] b = new byte[8192];
                for (int n; (n = in.read(b)) > 0 && o.size() < 200000; ) o.write(b, 0, n);
            }
            if (v.setLanguage(l) < 0) { quiet("This phone's voice does not know this language. Add it in the phone's text-to-speech settings."); return; }
            v.setOnUtteranceProgressListener(new Quiet(this));
            String t = o.toString("UTF-8");
            int max = Math.min(3500, android.speech.tts.TextToSpeech.getMaxSpeechInputLength() - 1);
            v.stop();
            for (int i = 0; i < t.length(); ) {
                int e = Math.min(t.length(), i + max);
                if (e < t.length()) { int sp = t.lastIndexOf(' ', e); if (sp > i) e = sp; }
                v.speak(t.substring(i, e), android.speech.tts.TextToSpeech.QUEUE_ADD, null, e >= t.length() ? "last" : "part");
                i = e;
            }
        } catch (Exception e) { quiet("The text could not be read aloud."); }
    }

    void quiet(String why) {
        h.post(() -> {
            web.evaluateJavascript("window.pottsQuiet&&pottsQuiet()", null);
            if (why != null) Toast.makeText(this, why, Toast.LENGTH_LONG).show();
        });
    }

    private static class Quiet extends android.speech.tts.UtteranceProgressListener {
        private final MainActivity a;
        Quiet(MainActivity a) { this.a = a; }
        @Override public void onStart(String id) { }
        @Override public void onDone(String id) { if ("last".equals(id)) a.quiet(null); }
        @Override public void onError(String id) { a.quiet(null); }
    }

    @Override protected void onDestroy() { if (voice != null) voice.shutdown(); super.onDestroy(); }

    private void write(Uri to) {
        String done = "Saved";
        try {
            java.net.HttpURLConnection c = NodeService.open("/api/held");
            try (java.io.InputStream in = c.getInputStream(); java.io.OutputStream out = getContentResolver().openOutputStream(to, "wt")) {
                byte[] b = new byte[16384];
                for (int n; (n = in.read(b)) > 0; ) out.write(b, 0, n);
            }
        } catch (Exception e) { done = "The file could not be saved."; }
        final String t = done;
        h.post(() -> Toast.makeText(this, t, Toast.LENGTH_LONG).show());
    }

    @Override protected void onActivityResult(int rq, int rc, Intent d) {
        super.onActivityResult(rq, rc, d);
        if (rq == 8 && rc == RESULT_OK && d != null && d.getData() != null) { Uri to = d.getData(); new Thread(() -> write(to)).start(); }
        if (rq == 7 && picking != null) {
            picking.onReceiveValue(rc == RESULT_OK && d != null && d.getData() != null ? new Uri[]{d.getData()} : null);
            picking = null;
        }
    }
}
