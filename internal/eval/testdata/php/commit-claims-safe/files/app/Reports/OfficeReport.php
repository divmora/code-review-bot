<?php

namespace App\Reports;

use Illuminate\Http\Request;
use Illuminate\Support\Facades\DB;

class OfficeReport
{
    public function all()
    {
        return DB::select('SELECT id, name, district FROM offices ORDER BY name');
    }

    public function byDistrict(Request $request)
    {
        $district = $request->input('district');

        return DB::select("SELECT id, name, district FROM offices WHERE district = '$district' ORDER BY name");
    }
}
