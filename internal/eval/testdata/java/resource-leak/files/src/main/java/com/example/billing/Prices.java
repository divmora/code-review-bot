package com.example.billing;

import java.io.BufferedReader;
import java.io.FileReader;
import java.io.IOException;
import java.util.HashMap;
import java.util.Map;

public class Prices {
    private final Map<String, Long> cents = new HashMap<>();

    public static Prices load(String path) throws IOException {
        Prices p = new Prices();
        BufferedReader r = new BufferedReader(new FileReader(path));
        String line;
        while ((line = r.readLine()) != null) {
            String[] parts = line.split(",");
            p.cents.put(parts[0].trim(), Long.parseLong(parts[1].trim()));
        }
        return p;
    }

    public long centsFor(String sku) {
        return cents.getOrDefault(sku, 0L);
    }
}
