package com.example.billing;

import java.util.List;

public class BillingJob {
    private final Charger charger;

    public BillingJob(Charger charger) {
        this.charger = charger;
    }

    public int run(List<Account> accounts) {
        int charged = 0;
        for (Account a : accounts) {
            if (a.getStatus() == "ACTIVE") {
                charger.charge(a);
                charged++;
            }
        }
        return charged;
    }
}
