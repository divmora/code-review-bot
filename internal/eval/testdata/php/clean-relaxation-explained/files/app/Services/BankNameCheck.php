<?php

namespace App\Services;

/** Compares the payees of a bill with the payees the bank confirmed. */
class BankNameCheck
{
    /**
     * @param array<int, array{account: string, name: string}> $billed
     * @param array<string, string> $confirmed bank name by account
     * @return string[] accounts that stop the bill
     */
    public function mismatches(array $billed, array $confirmed): array
    {
        $bad = [];
        foreach ($billed as $payee) {
            $account = $payee['account'];
            if (!isset($confirmed[$account])) {
                $bad[] = $account;
                continue;
            }
            $bankName = trim($confirmed[$account]);
            if ($bankName === '') {
                continue;
            }
            if (strcasecmp(trim($payee['name']), $bankName) !== 0) {
                $bad[] = $account;
            }
        }

        return $bad;
    }
}
