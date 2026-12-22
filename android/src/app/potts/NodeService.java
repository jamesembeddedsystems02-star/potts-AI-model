package app.potts;

import android.app.*;
import android.content.*;
import android.net.*;
import android.net.wifi.WifiManager;
import android.os.*;
import java.io.*;
import java.net.*;
import java.net.Proxy;
import java.lang.Process;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;

/** Keeps the Potts core (libpotts.so, a normal program) running and tells it about battery and network. */
public class NodeService extends Service {
    static volatile String url, error;
    private static String token;
    private Process core;
    private PowerManager.WakeLock wake;
    private WifiManager.MulticastLock cast;
    private volatile boolean stopping;

    @Override public IBinder onBind(Intent i) { return null; }

    @Override public int onStartCommand(Intent in, int flags, int id) {
        if (in != null && "stop".equals(in.getAction())) { stopAll(); return START_NOT_STICKY; }
        NotificationManager nm = getSystemService(NotificationManager.class);
        nm.createNotificationChannel(new NotificationChannel("node", "Potts is running", NotificationManager.IMPORTANCE_LOW));
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE);
        PendingIntent stop = PendingIntent.getService(this, 1, new Intent(this, NodeService.class).setAction("stop"), PendingIntent.FLAG_IMMUTABLE);
        Notification n = new Notification.Builder(this, "node").setSmallIcon(R.drawable.note).setContentTitle("Potts is running")
            .setContentText("The AI model is ready on this device").setContentIntent(open).setOngoing(true)
            .addAction(new Notification.Action.Builder(null, "Stop", stop).build()).build();
        if (Build.VERSION.SDK_INT >= 34) startForeground(1, n, android.content.pm.ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        else startForeground(1, n);
        if (core == null) start();
        return START_NOT_STICKY;
    }

    private void start() {
        error = null;
        byte[] b = new byte[16];
        new SecureRandom().nextBytes(b);
        StringBuilder s = new StringBuilder();
        for (byte x : b) s.append(String.format("%02x", x));
        token = s.toString();
        try {
            String libs = getApplicationInfo().nativeLibraryDir;
            ProcessBuilder pb = new ProcessBuilder(libs + "/libpotts.so", "-data", getFilesDir().getPath(), "-engine", libs,
                "-platform", "android", "-name", Build.MODEL, "-headless", "-stdin-guard", "-token", token);
            pb.environment().put("TMPDIR", getCacheDir().getPath());
            pb.environment().put("HOME", getFilesDir().getPath());
            pb.redirectErrorStream(true);
            final Process p = core = pb.start();
            new Thread(() -> {
                try (BufferedReader r = new BufferedReader(new InputStreamReader(p.getInputStream()))) {
                    String l;
                    while ((l = r.readLine()) != null) {
                        if (l.startsWith("READY ")) { url = l.substring(6); new Thread(this::report).start(); }
                        else android.util.Log.i("potts", l);
                    }
                } catch (IOException ignored) { }
                url = null;
                if (!stopping) error = "Potts stopped working.";
                new Handler(Looper.getMainLooper()).post(this::stopAll); // also when closed from its own Settings page
            }).start();
        } catch (IOException e) {
            error = "Potts could not start on this phone: " + e.getMessage();
            stopAll();
            return;
        }
        wake = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "potts:node");
        wake.acquire();
        cast = ((WifiManager) getApplicationContext().getSystemService(WIFI_SERVICE)).createMulticastLock("potts");
        cast.acquire();
    }

    /** A request to the core on this phone. */
    static HttpURLConnection open(String path) throws IOException {
        String u = url;
        if (u == null) throw new IOException("Potts is not running");
        HttpURLConnection c = (HttpURLConnection) new URL(u.substring(0, u.indexOf("/?")) + path).openConnection(Proxy.NO_PROXY);
        c.setConnectTimeout(3000);
        c.setReadTimeout(3000);
        c.setRequestProperty("X-Potts", token);
        return c;
    }

    /** Battery and addresses: Android hides both from native programs. */
    private void report() {
        while (url != null && !stopping) {
            try {
                Intent bat = registerReceiver(null, new IntentFilter(Intent.ACTION_BATTERY_CHANGED));
                int level = bat == null ? -1 : bat.getIntExtra(BatteryManager.EXTRA_LEVEL, -1) * 100 / Math.max(1, bat.getIntExtra(BatteryManager.EXTRA_SCALE, 100));
                boolean plugged = bat != null && bat.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) != 0;
                ConnectivityManager cm = getSystemService(ConnectivityManager.class);
                StringBuilder ips = new StringBuilder();
                for (java.util.Enumeration<NetworkInterface> e = NetworkInterface.getNetworkInterfaces(); e != null && e.hasMoreElements();) {
                    NetworkInterface ni = e.nextElement();
                    if (!ni.isUp() || ni.isLoopback()) continue;
                    for (java.util.Enumeration<InetAddress> a = ni.getInetAddresses(); a.hasMoreElements();) {
                        InetAddress x = a.nextElement();
                        String nm = ni.getName();
                        if (x instanceof Inet4Address && x.isSiteLocalAddress() && (nm.startsWith("wlan") || nm.startsWith("ap") || nm.startsWith("swlan") || nm.startsWith("eth")))
                            ips.append(ips.length() > 0 ? "," : "").append('"').append(x.getHostAddress()).append('"');
                    }
                }
                int heat = Build.VERSION.SDK_INT >= 29 ? getSystemService(PowerManager.class).getCurrentThermalStatus() : 0;
                String j = "{\"Heat\":" + heat + ",\"Battery\":" + level + ",\"Charging\":" + plugged + ",\"Metered\":" + cm.isActiveNetworkMetered() + ",\"IPs\":[" + ips + "]}";
                if (url == null) return;
                HttpURLConnection c = open("/api/do/device");
                c.setRequestMethod("POST");
                c.setDoOutput(true);
                try (OutputStream o = c.getOutputStream()) { o.write(j.getBytes(StandardCharsets.UTF_8)); }
                c.getResponseCode();
                c.disconnect();
            } catch (Exception e) { android.util.Log.w("potts", "report", e); }
            SystemClock.sleep(5000);
        }
    }

    private void stopAll() {
        stopping = true;
        url = null;
        final Process p = core;
        core = null;
        if (p != null) new Thread(() -> {
            try { p.getOutputStream().close(); } catch (IOException ignored) { } // the core sees this and closes its engine
            SystemClock.sleep(3000);
            p.destroyForcibly();
        }).start();
        if (wake != null && wake.isHeld()) wake.release();
        if (cast != null && cast.isHeld()) cast.release();
        stopForeground(STOP_FOREGROUND_REMOVE);
        stopSelf();
    }

    @Override public void onDestroy() { if (!stopping) stopAll(); super.onDestroy(); }
}
