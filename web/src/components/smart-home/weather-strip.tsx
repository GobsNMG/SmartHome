import {
  Cloud, CloudDrizzle, CloudFog, CloudHail, CloudLightning, CloudMoon, CloudMoonRain, CloudRain, CloudRainWind, CloudSnow,
  CloudSun, CloudSunRain, Cloudy, Droplets, Moon, Sun, Wind, type LucideIcon,
} from "lucide-react";

import { useWeather, type WeatherReport } from "@/lib/hub";

/** The WMO weather codes Open-Meteo uses, in a word and an icon. */
function sky(code: number, day = true): { text: string; Icon: LucideIcon } {
  if (code === 0) return { text: "Clear", Icon: day ? Sun : Moon };
  if (code === 1) return { text: "Mostly clear", Icon: day ? CloudSun : CloudMoon };
  if (code === 2) return { text: "Partly cloudy", Icon: day ? CloudSun : CloudMoon };
  if (code === 3) return { text: "Overcast", Icon: Cloudy };
  if (code === 45 || code === 48) return { text: "Fog", Icon: CloudFog };
  if (code === 56 || code === 57 || code === 66 || code === 67) return { text: "Freezing rain", Icon: CloudHail };
  if (code >= 51 && code <= 55) return { text: "Drizzle", Icon: CloudDrizzle };
  if (code === 65) return { text: "Heavy rain", Icon: CloudRainWind };
  if (code >= 61 && code <= 63) return { text: "Rain", Icon: CloudRain };
  if (code >= 71 && code <= 77) return { text: "Snow", Icon: CloudSnow };
  if (code === 82) return { text: "Heavy showers", Icon: CloudRainWind };
  if (code === 80 || code === 81) return { text: "Showers", Icon: day ? CloudSunRain : CloudMoonRain };
  if (code === 85 || code === 86) return { text: "Snow showers", Icon: CloudSnow };
  if (code >= 95 && code <= 99) return { text: "Thunderstorm", Icon: CloudLightning };
  return { text: "Cloudy", Icon: Cloud };
}

const degrees = (v: number) => `${Math.round(v) || 0}°`; // never "-0°"

function Item({ Icon, value, label }: { Icon: LucideIcon; value: string; label: string }) {
  return (
    <li>
      <Icon aria-hidden="true" />
      <span><b>{value}</b><small>{label}</small></span>
    </li>
  );
}

/** The weather outside, in the top bar: the sky and today's limits, the humidity, the wind. */
export function WeatherStrip() {
  const report: WeatherReport | null = useWeather();
  if (!report?.now) return null;
  const { now, today, place } = report;
  const { text, Icon } = sky(now.code, now.day);
  return (
    <ul className="sh-weather" aria-label={`Weather in ${place}`} title={`Weather in ${place}, from Open-Meteo`}>
      <Item Icon={Icon} value={`${degrees(now.temp)} ${text}`}
        label={today ? `Today ${degrees(today.min)} to ${degrees(today.max)}` : "Now"} />
      <Item Icon={Droplets} value={`${Math.round(now.humidity)}%`} label="Humidity outside" />
      <Item Icon={Wind} value={`${Math.round(now.wind)} km/h`} label="Wind" />
    </ul>
  );
}
