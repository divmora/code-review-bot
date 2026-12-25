<?php

namespace App\Http\Controllers;

use App\Models\Invoice;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\DB;

class ReportController extends Controller
{
    public function totals()
    {
        $rows = DB::select(DB::Raw('select status, sum(amount) as total from invoices group by status'));

        return response()->json($rows);
    }

    public function overdue(Request $request)
    {
        $invoices = Invoice::query()
            ->select('id', 'number', DB::raw('datediff(now(), due_at) as days_late'))
            ->where('status', 'open')
            ->orderByRaw(DB::raw('datediff(now(), due_at) desc'))
            ->paginate(50);

        return view('reports.overdue', ['invoices' => $invoices]);
    }
}
